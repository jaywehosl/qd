package nat

import (
	"container/list"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/jaywehosl/qd/internal/ippkt"
)

type udpFlow struct {
	port   uint16
	remote netip.AddrPort
}

type udpReturn struct {
	flow  udpFlow
	local netip.Addr
}

type udpPeers struct {
	mixed   [2][1024]atomic.Uint64
	mu      sync.Mutex
	entries map[udpFlow]*list.Element
	recent  list.List
}

func (p *udpPeers) mask(port uint16, v6 bool) *atomic.Uint64 {
	if v6 {
		return &p.mixed[1][port>>6]
	}
	return &p.mixed[0][port>>6]
}

func (p *udpPeers) remember(data []byte, port uint16, local netip.Addr, primary bool) {
	group := p.mask(port, local.Is6())
	bit := uint64(1) << (port & 63)
	if primary && group.Load()&bit == 0 {
		return
	}
	_, peer, udp, ok := ippkt.Flow(data)
	if !ok || !udp {
		return
	}
	k := udpFlow{port, peer}
	p.mu.Lock()
	defer p.mu.Unlock()
	if elem := p.entries[k]; elem != nil {
		if primary {
			p.recent.Remove(elem)
			delete(p.entries, k)
		} else {
			elem.Value.(*udpReturn).local = local
			p.recent.MoveToFront(elem)
		}
		return
	}
	if primary {
		return
	}
	if p.entries == nil {
		p.entries = make(map[udpFlow]*list.Element)
	}
	if len(p.entries) >= 8192 {
		last := p.recent.Back()
		delete(p.entries, last.Value.(*udpReturn).flow)
		p.recent.Remove(last)
	}
	p.entries[k] = p.recent.PushFront(&udpReturn{k, local})
	group.Or(bit)
}

func (p *udpPeers) resolve(data []byte, port uint16, quoted bool, primary netip.Addr) netip.Addr {
	if p.mask(port, primary.Is6()).Load()&(uint64(1)<<(port&63)) == 0 {
		return primary
	}
	peer, dst, udp, ok := ippkt.Flow(data)
	if !ok || !udp {
		return primary
	}
	if quoted {
		peer = dst
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if elem := p.entries[udpFlow{port, peer}]; elem != nil {
		p.recent.MoveToFront(elem)
		return elem.Value.(*udpReturn).local
	}
	return primary
}
