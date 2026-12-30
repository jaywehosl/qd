package qwire

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	quic "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"golang.org/x/net/http2"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/pace"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/qsrv/transport/cip"
	"github.com/jaywehosl/qd/internal/qsrv/uplink/quicconn"
	"github.com/jaywehosl/qd/internal/roads"
	"github.com/jaywehosl/qd/internal/roots"
)

type Dialer struct {
	Relays func() (vias []cip.Via, only bool)

	keep    func(fd uintptr)
	mu      sync.Mutex
	token   string
	held    map[string]*controlLink
	dialing map[string]*dialing
	riding  map[string]*ride
}

type dialing struct {
	done chan struct{}
	err  error
}

type controlLink struct {
	active   int
	draining bool
	misses   int

	tr   *http3.Transport
	conn *quicconn.Conn
	cc   *http3.ClientConn

	tcp net.Conn
	h2  *http2.ClientConn
}

type asker interface {
	RoundTrip(*http.Request) (*http.Response, error)
}

type requestConn struct {
	asker
	sign func(http.Header)
	link *controlLink
}

func (l *controlLink) acquire(sign func(http.Header)) requestConn {
	l.active++
	if l.cc != nil {
		return requestConn{l.cc, sign, l}
	}
	return requestConn{l.h2, sign, l}
}

func (d *Dialer) release(l *controlLink) {
	if l == nil {
		return
	}
	d.mu.Lock()
	l.active--
	closeLink := l.draining && l.active == 0
	d.mu.Unlock()
	if closeLink {
		l.close()
	}
}

func New() *Dialer { return NewKept(nil) }

func NewKept(keep func(fd uintptr)) *Dialer {
	return &Dialer{
		keep:    keep,
		held:    map[string]*controlLink{},
		dialing: map[string]*dialing{},
		riding:  map[string]*ride{},
	}
}

func (d *Dialer) SetToken(token string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.token == token {
		return
	}
	d.token = token
	for where, l := range d.held {
		l.close()
		delete(d.held, where)
	}
}

func controlConfig() *quic.Config {
	return &quic.Config{
		EnableDatagrams: true,
		MaxIdleTimeout:  45 * time.Second,
		KeepAlivePeriod: 15 * time.Second,
	}
}

func (d *Dialer) conn(endpoint string) (requestConn, error) {
	for {
		d.mu.Lock()
		if held := d.riding[endpoint]; held != nil && held.alive() {
			d.mu.Unlock()
			return requestConn{held.via, held.sign, nil}, nil
		}
		token := d.token
		sign := func(h http.Header) { h.Set(qsrv.HeaderToken, token) }
		if l, ok := d.held[endpoint]; ok {
			if l.alive() {
				held := l.acquire(sign)
				d.mu.Unlock()
				return held, nil
			}
			l.close()
			delete(d.held, endpoint)
		}

		if pending := d.dialing[endpoint]; pending != nil {
			d.mu.Unlock()
			<-pending.done
			if pending.err != nil {
				return requestConn{}, pending.err
			}
			continue
		}

		pending := &dialing{done: make(chan struct{})}
		d.dialing[endpoint] = pending
		d.mu.Unlock()

		var vias []cip.Via
		only := false
		if d.Relays != nil {
			vias, only = d.Relays()
		}
		link, err := dialControl(endpoint, d.keep, vias, only)

		d.mu.Lock()
		delete(d.dialing, endpoint)
		var cc requestConn
		if held := d.riding[endpoint]; held != nil && held.alive() {
			cc = requestConn{held.via, held.sign, nil}
			err = nil
		} else if err == nil {
			d.held[endpoint] = link
			cc = link.acquire(sign)
		}
		pending.err = err
		d.mu.Unlock()
		close(pending.done)
		if link != nil && cc.link != link {
			link.close()
		}
		return cc, err
	}
}

func (l *controlLink) alive() bool {
	if l.cc != nil {
		select {
		case <-l.conn.QUIC().Context().Done():
			return false
		default:
			return true
		}
	}
	return l.h2 != nil && l.h2.CanTakeNewRequest()
}

func dialControl(endpoint string, keep func(fd uintptr), vias []cip.Via, only bool) (*controlLink, error) {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, fmt.Errorf("endpoint %q: %w", endpoint, err)
	}

	ctx, stop := context.WithTimeout(context.Background(), pace.ControlWait)
	defer stop()

	var tries []roads.Try[*controlLink]
	if !only && !roads.OnlyTCP() {
		tries = append(tries, roads.Try[*controlLink]{Rung: roads.QUIC, Run: func(ctx context.Context) (*controlLink, error) {
			conn, err := quicconn.Dialer{TLS: &tls.Config{ServerName: host, RootCAs: roots.Pool()}, QUIC: controlConfig(), Keep: keep}.Dial(ctx, endpoint)
			if err != nil {
				return nil, fmt.Errorf("quic: %w", err)
			}
			tr := &http3.Transport{EnableDatagrams: true}
			return &controlLink{tr: tr, conn: conn, cc: tr.NewClientConn(conn.QUIC())}, nil
		}})
	}
	if !only {
		tries = append(tries, roads.Try[*controlLink]{Rung: roads.TCP, Run: func(ctx context.Context) (*controlLink, error) {
			conn, cc, err := cip.ReachH2(ctx, endpoint, keep, nil)
			if err != nil {
				return nil, fmt.Errorf("tcp: %w", err)
			}
			return &controlLink{tcp: conn, h2: cc}, nil
		}})
	}
	for _, via := range vias {
		tries = append(tries, roads.Try[*controlLink]{Rung: roads.Relay, Run: func(ctx context.Context) (*controlLink, error) {
			conn, cc, err := cip.ReachH2(ctx, endpoint, keep, via)
			if err != nil {
				return nil, fault.Errorf(fault.Relay, "relay: %w", err)
			}
			return &controlLink{tcp: conn, h2: cc}, nil
		}})
	}
	link, _, err := roads.Climb(ctx, endpoint, tries, func(late *controlLink) { late.close() }, nil)
	return link, err
}

type ride struct {
	via   asker
	alive func() bool
	sign  func(http.Header)
}

func (d *Dialer) Ride(endpoint string, via asker, alive func() bool, sign func(http.Header)) (release func()) {
	held := &ride{via: via, alive: alive, sign: sign}
	d.mu.Lock()
	d.riding[endpoint] = held
	if l, ok := d.held[endpoint]; ok {
		delete(d.held, endpoint)
		l.draining = true
		if l.active == 0 {
			l.close()
		}
	}
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		if d.riding[endpoint] == held {
			delete(d.riding, endpoint)
		}
		d.mu.Unlock()
	}
}

func (d *Dialer) report(endpoint string, l *controlLink, err error, timedOut bool) {
	if l == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.held[endpoint] != l {
		return
	}
	if err == nil {
		l.misses = 0
		return
	}
	l.misses++
	if !timedOut || l.misses >= missesToDrop {
		delete(d.held, endpoint)
		l.close()
	}
}

func (l *controlLink) close() {
	if l.tcp != nil {
		l.tcp.Close()
	}
	if l.tr != nil {
		l.tr.Close()
	}
	if l.conn != nil {
		l.conn.Close()
	}
}

const missesToDrop = 3

func (d *Dialer) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for endpoint, l := range d.held {
		l.close()
		delete(d.held, endpoint)
	}
}
