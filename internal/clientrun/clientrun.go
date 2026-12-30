package clientrun

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/jaywehosl/qd/internal/clientdns"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/qcli"
	"github.com/jaywehosl/qd/internal/qcli/packet"
)

type Plan struct {
	Dial   qcli.Options
	Wait   time.Duration
	DNS    *clientdns.Config
	Source func(context.Context, *qcli.Tunnel) (packet.Source, error)
	Lost   func(error)
	Ride   func(live *qcli.Tunnel) (release func())
	Record clientstate.RecordUsage
	Speed  func(up, down uint64, span time.Duration)
	Say    func(format string, args ...any)
}

type Carried struct {
	Live     *qcli.Tunnel
	DNS      *clientdns.Resolver
	Source   packet.Source
	Assigned netip.Prefix
	Endpoint string
	Quit     context.CancelFunc
	Ctx      context.Context
	Halt     chan struct{}
	Gone     chan struct{}
	Released chan struct{}
}

const defaultWait = 20 * time.Second

const shutGrace = time.Second

func Carry(ctx context.Context, p Plan) (*Carried, error) {
	if len(p.Dial.Endpoints) == 0 {
		return nil, fault.New(fault.NoEntry, "no entrypoint to dial")
	}
	if p.Source == nil {
		return nil, errors.New("no source of packets")
	}
	wait := p.Wait
	if wait <= 0 {
		wait = defaultWait
	}

	began := time.Now()
	round, quit := context.WithCancel(ctx)

	undo := []func(){quit}
	give := func(err error) (*Carried, error) {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return nil, err
	}

	var dns *clientdns.Resolver
	if p.DNS != nil {
		made, err := clientdns.New(*p.DNS)
		if err != nil {
			return give(fmt.Errorf("dns: %w", fault.DNS(err)))
		}
		dns = made
		undo = append(undo, func() { dns.Close() })
		p.Dial.Resolver = dns.Addr()
	}

	dialCtx, dialStop := context.WithTimeout(round, wait)
	live, err := qcli.Dial(dialCtx, p.Dial)
	dialStop()
	if err != nil {
		return give(err)
	}
	undo = append(undo, func() { live.Close() })

	if p.Ride != nil {
		release := p.Ride(live)
		go func() {
			<-round.Done()
			release()
		}()
	}

	assigned := live.Assigned()
	if len(assigned) == 0 {
		return give(errors.New("the node assigned no address"))
	}
	if dns != nil {
		dns.SetNode(live.Endpoint())
		_, six := live.Six()
		dns.CarryV6(six)
	}

	src, err := p.Source(round, live)
	if err != nil {
		return give(fault.Fallback(err, fault.Tunnel))
	}

	out := &Carried{
		Live: live, DNS: dns, Source: src,
		Assigned: assigned[0], Endpoint: live.Endpoint(),
		Quit: quit, Ctx: round, Halt: make(chan struct{}), Gone: make(chan struct{}),
		Released: make(chan struct{}),
	}

	var closing sync.Once
	shut := func() {
		closing.Do(func() {
			src.Close()
			close(out.Released)
		})
	}
	context.AfterFunc(round, func() { time.AfterFunc(shutGrace, shut) })

	if p.Record != nil {
		done := make(chan struct{})
		out.Quit = func() {
			quit()
			<-done
		}
		go func() {
			defer close(done)
			out.meter(p.Record, p.Speed, p.Say)
		}()
	}

	go func() {
		defer close(out.Gone)
		defer shut()

		err := live.Run(round, src)
		if round.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("the data path stopped")
		}
		out.tell(p.Say, "carry: stopped: %v", err)
		if p.Lost != nil {
			go p.Lost(err)
		}
	}()

	if dns != nil {
		go dns.Serve(out.Halt)
		go dns.KeepWarm(out.Halt)
	}

	way := out.Live.Path()
	veil := ""
	if way.Hidden {
		veil = " +ech"
	}
	out.tell(p.Say, "carry: up in %d ms through %s as %s%s, node gave %s",
		time.Since(began).Milliseconds(), out.Endpoint, way.Short(), veil, assigned)
	return out, nil
}

func (c *Carried) tell(say func(string, ...any), format string, args ...any) {
	if say != nil {
		say(format, args...)
	}
}
