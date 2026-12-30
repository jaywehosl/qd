//go:build windows || linux

package main

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/clientapi"
	"github.com/jaywehosl/qd/internal/clientdns"
	"github.com/jaywehosl/qd/internal/clientrun"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/peers"
	"github.com/jaywehosl/qd/internal/qcli"
	"github.com/jaywehosl/qd/internal/qcli/packet"
	"github.com/jaywehosl/qd/internal/qdcrypt"
)

type tunnelConfig struct {
	MTU     int
	Workers int
	DNS     bool

	Token func() string

	Adblock func() bool

	Peers func() []string

	Announce func(op string)

	Lost func()

	Key *qdcrypt.Key

	Tickets tls.ClientSessionCache
	History *clientstate.DB
}

type tunnel struct {
	cfg tunnelConfig

	mu       sync.Mutex
	running  bool
	starting bool
	abort    context.CancelFunc
	wanted   atomic.Bool
	swift    atomic.Bool
	relost   func(error)
	carried  string
	stop     chan struct{}
	wg       sync.WaitGroup

	live     *qcli.Tunnel
	liveStop context.CancelFunc
	dns      *clientdns.Resolver

	endpoint string
	since    time.Time
	lastErr  error
}

var errAlreadyUp = errors.New("tunnel is already up")

func newTunnel(cfg tunnelConfig) *tunnel {
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	holdToken(cfg.Key)
	return &tunnel{cfg: cfg}
}

func localSegment() int {
	if runtime.GOOS == "windows" {
		return 65535
	}
	return 0
}

func (t *tunnel) Running() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

func (t *tunnel) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastErr != nil
}

func (t *tunnel) noteResult(err error) {
	t.mu.Lock()
	t.lastErr = err
	t.mu.Unlock()
}

func (t *tunnel) DNS() *clientdns.Resolver {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dns
}

func (t *tunnel) servesDNS() bool { return t.cfg.DNS && t.cfg.Key != nil }

func (t *tunnel) token() string {
	if t.cfg.Token != nil {
		if token := t.cfg.Token(); token != "" {
			return token
		}
	}
	return hex.EncodeToString(t.cfg.Key[:])
}

func (t *tunnel) Start(servers []string, sessionID uint32) error {
	t.mu.Lock()
	switch {
	case t.running, t.starting:
		t.mu.Unlock()
		return errAlreadyUp
	case t.cfg.Key == nil:
		t.mu.Unlock()
		return fault.New(fault.Subscription, "no network key yet")
	}
	ctx, abort := context.WithCancel(context.Background())
	t.starting, t.abort = true, abort
	t.mu.Unlock()
	carried := carriageNow()

	held, sharp, lost, keepOut, err := t.bring(ctx, servers)

	t.mu.Lock()
	t.starting, t.abort = false, nil
	if err == nil && ctx.Err() != nil {
		t.mu.Unlock()
		close(held.Halt)
		held.Quit()
		if held.DNS != nil {
			held.DNS.Interrupt()
			held.DNS.Close()
		}
		go held.Live.Close()
		sharp()
		return clientapi.ErrStopped
	}
	if err != nil {
		t.mu.Unlock()
		stopped := ctx.Err() != nil
		abort()
		if stopped {
			return clientapi.ErrStopped
		}
		return err
	}

	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		<-held.Released
	}()
	go func() {
		<-held.Gone
		sharp()
	}()

	go flushSystemDNS()
	t.running = true
	t.relost = lost
	t.carried = carried
	t.stop = held.Halt
	t.live = held.Live
	t.liveStop = held.Quit
	t.endpoint = held.Endpoint
	t.since = time.Now()
	t.lastErr = nil
	t.dns = held.DNS
	t.wanted.Store(true)
	liveTunnel.Store(&held.Live)
	t.mu.Unlock()

	go roamWatch(held.Ctx, held.Halt, held.Live, lost)
	go t.followPeers(held.Ctx, keepOut)

	if t.cfg.Announce != nil {
		go t.cfg.Announce("join")
	}
	return nil
}

func (t *tunnel) bring(ctx context.Context, servers []string) (*clientrun.Carried, func(), func(error), []netip.Prefix, error) {
	open, err := t.opener()
	if err != nil {
		return nil, nil, nil, nil, err
	}

	sharp := sharpTimers()
	keepOut := t.peerAddresses()

	plan := clientrun.Plan{Record: t.cfg.History.Recorder(), Speed: reportSpeed}
	if t.servesDNS() {
		plan.DNS = &clientdns.Config{
			Node: servers[0], Token: t.token(), Ask: nodeTalk.Ask,
			Adblock:  t.cfg.Adblock,
			Answered: routeByDomain.Learn,
			Native:   namedDirect,
			Device:   deviceOf().ID,
			Exit:     nameLeaves,
		}
	}
	plan.Dial = qcli.Options{
		Endpoints: servers,
		Token:     t.token(),
		Device:    deviceOf().ID,
		Route:     routeTag(),
		MTU:       t.cfg.MTU,
		Jumbo:     localSegment(),
		Brutal:    rateNow(),
		BBR:       profileNow(),
		Workers:   t.cfg.Workers,
		Bypass:    keepOut,
		Fast:      runFast,
		Exit:      exitFor,
		Direct:    goesDirect,
		Detour:    detours,
		Outside:   outside,
		Loud:      true,
		Tickets:   t.cfg.Tickets,
	}
	relays.Renew()
	plan.Dial.Relays, plan.Dial.RelayOnly = relays.Now()
	plan.Wait = dialWait
	plan.Say = func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	plan.Lost = func(err error) {
		t.halt()
		if errors.Is(err, errBetter) {
			t.swift.Store(true)
			err = nil
		}
		t.noteResult(err)
		if t.cfg.Lost != nil {
			t.cfg.Lost()
		}
	}
	plan.Dial.Keep = keepSocket
	plan.Ride = func(live *qcli.Tunnel) func() {
		return nodeTalk.Ride(live.Endpoint(), live.Carrier(), live.Alive, live.Sign)
	}
	plan.Source = func(ctx context.Context, live *qcli.Tunnel) (packet.Source, error) {
		return open(ctx, live, keepOut)
	}

	held, err := clientrun.Carry(ctx, plan)
	if err != nil {
		sharp()
		return nil, nil, nil, nil, err
	}
	return held, sharp, plan.Lost, keepOut, nil
}

const dialWait = 20 * time.Second

const peerFollow = 30 * time.Second

func (t *tunnel) followPeers(ctx context.Context, known []netip.Prefix) {
	if t.cfg.Peers == nil {
		return
	}
	keepAsideReset()
	have := map[netip.Prefix]bool{}
	for _, p := range known {
		have[p.Masked()] = true
	}
	tick := time.NewTicker(peerFollow)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var fresh []netip.Prefix
		for _, p := range peers.Prefixes(t.cfg.Peers(), nil) {
			if p = p.Masked(); !have[p] {
				have[p] = true
				fresh = append(fresh, p)
			}
		}
		if len(fresh) > 0 {
			keepAside(fresh)
			fmt.Printf("bypass   %v now go around the tunnel, the network gained them after it came up\n", fresh)
		}
	}
}

type sourceOpener func(ctx context.Context, live *qcli.Tunnel, keepOut []netip.Prefix) (packet.Source, error)

func (t *tunnel) peerAddresses() []netip.Prefix {
	if t.cfg.Peers == nil {
		return nil
	}

	return peers.Prefixes(t.cfg.Peers(), func(host string, err error) {
		fmt.Printf("bypass   could not resolve %s: %v\n", host, err)
	})
}

func (t *tunnel) Wanted() bool { return t.wanted.Load() }

func (t *tunnel) Road() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running || t.live == nil {
		return ""
	}
	return t.live.Path().Short()
}

func (t *tunnel) Carried() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.running {
		return ""
	}
	return t.carried
}

func (t *tunnel) Redial() {
	t.mu.Lock()
	lost, running := t.relost, t.running
	t.mu.Unlock()
	if running && lost != nil {
		go lost(errBetter)
	}
}

func (t *tunnel) Stop() error {
	t.wanted.Store(false)
	t.mu.Lock()
	carried := t.running
	if t.abort != nil {
		t.abort()
	}
	t.mu.Unlock()
	err := t.halt()
	if carried {
		if n := routeByProcess.Load().dropCarried(); n > 0 {
			fmt.Printf("route    %d connections dropped with the tunnel\n", n)
		}
	}
	return err
}

func (t *tunnel) halt() error {
	t.mu.Lock()
	if !t.running {
		t.mu.Unlock()
		return nil
	}
	stop, live, cancel, dns := t.stop, t.live, t.liveStop, t.dns
	t.running = false
	t.live = nil
	t.liveStop = nil
	t.dns = nil
	t.lastErr = nil
	t.mu.Unlock()

	if t.cfg.Announce != nil {
		go t.cfg.Announce("bye")
	}

	liveTunnel.Store(nil)
	close(stop)
	if cancel != nil {
		cancel()
	}
	if dns != nil {
		dns.Interrupt()
		dns.Close()
	}
	if live != nil {
		go live.Close()
	}

	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopWait):
		fmt.Printf("tunnel   still winding down, letting go\n")
	}

	fmt.Printf("tunnel   down\n")
	return nil
}

func (t *tunnel) SetKey(key *qdcrypt.Key) {
	t.mu.Lock()
	t.cfg.Key = key
	t.mu.Unlock()
	holdToken(key)
}

func holdToken(key *qdcrypt.Key) {
	if key == nil {
		nodeTalk.SetToken("")
		return
	}
	nodeTalk.SetToken(hex.EncodeToString(key[:]))
}

func (t *tunnel) ServerName() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.endpoint
}

const stopWait = 3 * time.Second
