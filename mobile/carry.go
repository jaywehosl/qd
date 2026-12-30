package qdmobile

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jaywehosl/qd/internal/clientdns"
	"github.com/jaywehosl/qd/internal/clientrun"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/pace"
	"github.com/jaywehosl/qd/internal/peers"
	"github.com/jaywehosl/qd/internal/qcli"
	"github.com/jaywehosl/qd/internal/qcli/packet"
	"github.com/jaywehosl/qd/internal/qcli/packet/tun"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/steerlist"
)

func (c *Client) carry(servers []string, session uint32) error {
	c.turn.Lock()
	defer c.turn.Unlock()

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	mtu := c.mtu
	c.mu.Unlock()
	if mtu <= 0 {
		mtu = safeMTU
	}
	say("carry: dialing %v with mtu %d", servers, mtu)

	c.mu.Lock()
	was := c.liveStop
	c.liveStop = nil
	c.mu.Unlock()
	if was != nil {
		say("carry: an older data path was still around, dropping it")
		was()
	}

	adblock := c.adblock
	carried := c.carriage()
	round, giveUp := context.WithCancel(context.Background())
	c.mu.Lock()
	c.dialing = giveUp
	startTag := c.netTag
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.dialing = nil
		c.mu.Unlock()
	}()

	c.relays.Renew()
	relays, relayOnly := c.relays.Now()
	var active *qcli.Tunnel
	held, err := clientrun.Carry(round, clientrun.Plan{
		Record: c.db.Recorder(),
		Dial: qcli.Options{
			Relays:    relays,
			RelayOnly: relayOnly,
			Endpoints: servers,
			Token:     c.token(),
			Device:    c.device.ID,
			Route:     c.route(),
			MTU:       mtu,
			Jumbo:     localMTU,
			Segment:   localSegment,
			Workers:   readers,
			Brutal:    int(c.rate.Load()),
			BBR:       c.bbr(),
			Fast:      runFast,
			Bypass:    c.keepOut(),
			Keep:      c.keeper(),
			Exit:      c.exitFor,
			Direct:    c.goesDirect,
			Detour:    c.detours,
			Outside:   c.outside,
			Loud:      loud.Load(),
			Tickets:   c.db.Tickets(),
		},
		Wait: dialWait,
		DNS: &clientdns.Config{
			Node: servers[0], Token: c.token(), Ask: c.wire().Ask,
			Say:      say,
			Device:   c.device.ID,
			Exit:     c.nameLeaves,
			Adblock:  func() bool { return adblock != nil && adblock.On() },
			Answered: c.names.Learn,
			Native: func(name string) bool {
				role, known := c.names.RoleOfName(name)
				return known && role == clientstate.RoleDirect
			},
		},
		Source: func(ctx context.Context, live *qcli.Tunnel) (packet.Source, error) {
			active = live
			six, _ := live.Six()
			fd, err := c.hold(live.Assigned()[0], six, localMTU, live.Peers())
			if err != nil {
				return nil, err
			}
			return tun.Open(fd)
		},
		Lost: func(error) { c.lost(active, nil) },
		Ride: func(live *qcli.Tunnel) func() {
			return c.wire().Ride(live.Endpoint(), live.Carrier(), live.Alive, live.Sign)
		},
		Say: say,
	})
	if err != nil {
		say("carry: could not reach any entrypoint: %v", err)
		return err
	}

	c.mu.Lock()
	c.stop, c.live, c.liveStop, c.session, c.running = held.Halt, held.Live, held.Quit, session, true
	c.carried = carried
	c.pathTag = startTag
	if startTag == "" {
		c.pathTag = c.netTag
	}
	check := c.nextCheckLocked()
	c.dns, c.server, c.gone = held.DNS, held.Endpoint, held.Gone
	c.src = held.Source
	c.mu.Unlock()
	c.wanted.Store(true)

	say("carry: datagram limit %d with mtu %d", held.Live.DatagramLimit(), mtu)

	go c.announce("join")
	go c.watch(held.Ctx, held.Halt, held.Live)
	if check.tag != "" && check.tag != startTag {
		go c.follow(check)
	}

	return nil
}

func (c *Client) stopCarry() {
	say("carry: stop asked by %s", whoCalled())

	c.mu.Lock()
	giveUp := c.dialing
	c.mu.Unlock()
	if giveUp != nil {
		say("carry: stop during the dial, giving it up")
		giveUp()
	}

	c.stopCurrent(nil, nil)
}

func (c *Client) stopCurrent(expected *qcli.Tunnel, check *pathCheck) bool {
	c.turn.Lock()
	defer c.turn.Unlock()

	c.mu.Lock()
	if !c.running || expected != nil && c.live != expected || check != nil && c.pathCheck != check {
		c.mu.Unlock()
		return false
	}
	stop, live, cancel, dns, gone := c.stop, c.live, c.liveStop, c.dns, c.gone
	src := c.src
	c.running = false
	c.pathTag = ""
	c.nextCheckLocked()
	c.stop, c.live, c.liveStop, c.dns, c.src = nil, nil, nil, nil, nil
	c.mu.Unlock()

	go c.announce("bye")

	close(stop)
	if src != nil {
		src.Close()
	}
	if cancel != nil {
		cancel()
	}
	dns.Close()
	if live == nil {
		return true
	}

	go func() {
		if gone != nil {
			select {
			case <-gone:
			case <-time.After(stopWait):
				say("carry: the data path did not stop in time")
			}
		}
		c.migrateMu.Lock()
		live.Close()
		c.migrateMu.Unlock()
	}()
	return true
}

func (c *Client) lost(live *qcli.Tunnel, check *pathCheck) {
	if live != nil && c.stopCurrent(live, check) {
		c.comeBack()
	}
}

var (
	backing atomic.Bool
	nudge   = make(chan struct{}, 1)
)

func (c *Client) comeBack() {
	if !backing.CompareAndSwap(false, true) {
		return
	}
	defer backing.Store(false)

	for pause := settle; ; pause = pace.Backoff(pause) {
		select {
		case <-time.After(pause):
		case <-nudge:
		}
		if !c.wanted.Load() || c.Running() {
			return
		}
		sub, err := c.db.Subscription()
		if err != nil || !sub.Imported {
			return
		}
		err = c.api.Reconnect()
		if fault.Of(err) == fault.NoEntry {
			c.wanted.Store(false)
			return
		}
		if err == nil {
			return
		}
		say("carry: could not come back, next try in %s: %v", pace.Backoff(pause), err)
	}
}

func (c *Client) token() string {
	sub, err := c.db.Subscription()
	if err == nil && sub.Key != "" {
		return sub.Key
	}
	return ""
}

func (c *Client) route() string {
	if exit.Load() == uint32(qdcrypt.ExitEgress) {
		return qsrv.AnyExit
	}
	return ""
}

func (c *Client) loadNames() {
	rules, err := c.db.DomainRulesInForce()
	if err != nil {
		return
	}
	named := make(map[string]string, len(rules))
	for _, rule := range rules {
		named[rule.Domain] = rule.Role
	}
	bundles, _ := c.db.BundleRolesInForce()
	c.names.Load(named, steerlist.Lower(bundles), steerlist.Nets(bundles))
}

func (c *Client) roleFor(src, dst netip.AddrPort, udp bool) string {
	if role, own := c.marks.forFlow(src, dst, udp); own {
		return role
	}
	if role, known := c.names.RoleOf(dst.Addr()); known {
		return role
	}
	return c.marks.global()
}

func (c *Client) detours(src, dst netip.AddrPort, udp bool) bool {
	return c.roleFor(src, dst, udp) == clientstate.RoleDirect
}

func (c *Client) exitOfRole(role string) string {
	switch role {
	case clientstate.RoleEgress:
		return qsrv.AnyExit
	case clientstate.RoleNoEgress:
		return ""
	}
	return c.route()
}

func (c *Client) outside(ctx context.Context, network string, dst netip.AddrPort) (net.Conn, error) {
	keep := c.keeper()
	dialer := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error { return raw.Control(keep) }}
	return dialer.DialContext(ctx, network, dst.String())
}

func (c *Client) nameLeaves(name string) bool {
	role, _ := c.names.RoleOfName(name)
	return c.exitOfRole(role) == qsrv.AnyExit
}

func (c *Client) exitFor(src, dst netip.AddrPort, udp bool) string {
	return c.exitOfRole(c.roleFor(src, dst, udp))
}

func (c *Client) goesDirect(pkt []byte) bool { return false }

func (c *Client) keepOut() []netip.Prefix {
	return peers.Prefixes(c.peerAddresses(), func(host string, err error) {
		say("bypass: could not resolve %s: %v", host, err)
	})
}

func (c *Client) StatsJSON() string {
	c.mu.Lock()
	live := c.live
	c.mu.Unlock()

	if live == nil {
		return "{}"
	}
	got := live.Stats()

	blob, err := json.Marshal(map[string]any{
		"packetsOut": got.Out,
		"packetsIn":  got.In,
		"bytesOut":   got.BytesOut,
		"bytesIn":    got.BytesIn,
	})
	if err != nil {
		return "{}"
	}
	return string(blob)
}

const (
	dialWait = 20 * time.Second
	stopWait = 3 * time.Second
)
