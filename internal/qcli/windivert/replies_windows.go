package windivert

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/ippkt"
	"github.com/jaywehosl/qd/internal/qcli/packet"
)

type Monitor struct {
	since     int64
	ended     atomic.Int64
	changes   atomic.Uint64
	changedAt atomic.Int64
	captured4 atomic.Uint64
	captured6 atomic.Uint64
	last4     atomic.Uint32
	last6     atomic.Uint32
	bound     atomic.Uint64
	fallback  atomic.Uint64
	missing   atomic.Uint64
	missingAt atomic.Int64
	failed    atomic.Uint64
	failedAt  atomic.Int64
	refresh   chan struct{}
}

func (m *Monitor) Changed() {
	if m == nil || m.ended.Load() != 0 {
		return
	}
	m.changes.Add(1)
	m.changedAt.Store(time.Now().UnixMilli())
	m.rescan()
}

func (m *Monitor) rescan() {
	select {
	case m.refresh <- struct{}{}:
	default:
	}
}

func (m *Monitor) Report() (any, error) {
	views, err := readAdapters()
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	result := map[string]any{"interfaces": views.list, "at": now}
	if m != nil {
		result["capture"] = map[string]any{
			"since": m.since, "ended": m.ended.Load(),
			"changes": m.changes.Load(), "changedAt": m.changedAt.Load(),
			"captured4": m.captured4.Load(), "captured6": m.captured6.Load(),
			"last4": m.last4.Load(), "last6": m.last6.Load(),
			"bound": m.bound.Load(), "fallback": m.fallback.Load(), "missing": m.missing.Load(), "failed": m.failed.Load(),
			"missingAt": m.missingAt.Load(), "failedAt": m.failedAt.Load(),
		}
	}
	return result, nil
}

type path struct {
	index, sub uint32
}

type sharedFlow struct {
	local, peer netip.AddrPort
	udp         bool
}

type sharedPaths struct {
	mu    sync.Mutex
	flows map[sharedFlow]path
}

func (s *sharedPaths) remember(data []byte, via path) {
	from, to, udp, ok := ippkt.Flow(data)
	if !ok {
		return
	}
	key := sharedFlow{from, to, udp}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flows == nil {
		s.flows = make(map[sharedFlow]path)
	}
	if _, found := s.flows[key]; !found && len(s.flows) >= 4096 {
		for victim := range s.flows {
			delete(s.flows, victim)
			break
		}
	}
	s.flows[key] = via
}

func (s *sharedPaths) reply(data []byte) path {
	from, to, udp, ok := ippkt.Flow(data)
	if !ok {
		return path{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flows[sharedFlow{to, from, udp}]
}

type home struct {
	system uint32
	seen   atomic.Uint64
	shared *sharedPaths
}

type byAddress map[netip.Addr]*home

type returnPaths struct {
	monitor *Monitor
	done    chan struct{}
	mu      sync.Mutex
	homes   atomic.Pointer[byAddress]
	extra   int
}

func (r *returnPaths) start() {
	r.monitor = &Monitor{since: time.Now().UnixMilli(), refresh: make(chan struct{}, 1)}
	r.done = make(chan struct{})
	go func() {
		for {
			select {
			case <-r.done:
				return
			case <-r.monitor.refresh:
			}
			select {
			case <-r.done:
				return
			case <-time.After(250 * time.Millisecond):
				r.reload()
			}
		}
	}()
}

func (r *returnPaths) reload() {
	snapshot, err := readAdapters()
	if err != nil {
		return
	}
	r.replace(snapshot.owners)
}

func (r *returnPaths) replace(owners map[netip.Addr]uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	prev := r.homes.Load()
	next := make(byAddress, len(owners))
	for ip, idx := range owners {
		var old *home
		if prev != nil {
			old = (*prev)[ip]
		}
		var seen uint64
		if old != nil {
			seen = old.seen.Load()
			if idx == 0 && old.shared != nil || idx != 0 && old.system == idx && (seen == 0 || uint32(seen) == idx) {
				next[ip] = old
				continue
			}
		}
		h := &home{system: idx}
		if idx == 0 {
			h.shared = new(sharedPaths)
		} else if uint32(seen) == idx {
			h.seen.Store(seen)
		}
		next[ip] = h
	}
	r.extra = 0
	r.homes.Store(&next)
}

func (r *returnPaths) lookup(ip netip.Addr) *home {
	if all := r.homes.Load(); all != nil {
		return (*all)[ip]
	}
	return nil
}

func (r *returnPaths) remember(ip netip.Addr) *home {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.lookup(ip); h != nil {
		return h
	}
	if r.extra >= 64 {
		r.monitor.rescan()
		return nil
	}
	r.extra++
	next := make(byAddress)
	if prev := r.homes.Load(); prev != nil {
		for addr, h := range *prev {
			next[addr] = h
		}
	}
	h := new(home)
	next[ip] = h
	r.homes.Store(&next)
	r.monitor.rescan()
	return h
}

func (r *returnPaths) observe(p packet.Packet) {
	if p.Dir != packet.Outbound || len(p.Data) < 20 {
		return
	}
	var ip netip.Addr
	switch p.Data[0] >> 4 {
	case 4:
		ip = netip.AddrFrom4([4]byte(p.Data[12:16]))
		r.monitor.captured4.Add(1)
		if r.monitor.last4.Load() != p.IfIndex {
			r.monitor.last4.Store(p.IfIndex)
		}
	case 6:
		if len(p.Data) < 40 {
			return
		}
		ip = netip.AddrFrom16([16]byte(p.Data[8:24]))
		r.monitor.captured6.Add(1)
		if r.monitor.last6.Load() != p.IfIndex {
			r.monitor.last6.Store(p.IfIndex)
		}
	default:
		return
	}
	if ip.IsUnspecified() {
		return
	}
	h := r.lookup(ip)
	if p.IfIndex == 0 {
		if h == nil {
			r.monitor.rescan()
		}
		return
	}
	if h == nil {
		h = r.remember(ip)
		if h == nil {
			return
		}
	}
	if h.shared != nil {
		h.shared.remember(p.Data, path{p.IfIndex, p.SubIfIndex})
		return
	}
	pair := uint64(p.SubIfIndex)<<32 | uint64(p.IfIndex)
	if h.seen.Load() != pair {
		h.seen.Store(pair)
	}
}

func (r *returnPaths) reply(data []byte) path {
	ip, ok := ippkt.Dst(data)
	if !ok {
		return path{}
	}
	h := r.lookup(ip)
	if h == nil {
		return path{}
	}
	if h.shared != nil {
		return h.shared.reply(data)
	}
	if pair := h.seen.Load(); pair != 0 {
		return path{uint32(pair), uint32(pair >> 32)}
	}
	if h.system != 0 {
		r.monitor.fallback.Add(1)
	}
	return path{index: h.system}
}
