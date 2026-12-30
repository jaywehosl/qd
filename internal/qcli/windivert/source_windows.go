//go:build windows

package windivert

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"github.com/jaywehosl/qd/internal/qcli/packet"
)

const (
	recvBufBytes  = 2 * 1024 * 1024
	queueLenBoost = 8192
	queueSizeMax  = 32 << 20
)

var (
	errShortIP     = errors.New("windivert: IP packet shorter than its header")
	errIPVersion   = errors.New("windivert: unknown IP version")
	errShut        = errors.New("windivert: the capture is closed")
	errNoInterface = errors.New("windivert: no matching interface for a reply")
)

type Source struct {
	h       windows.Handle
	paths   returnPaths
	rd      packet.Reader
	wr      packet.Writer
	sending sync.Mutex
	gate    sync.RWMutex
	shut    bool
	closing atomic.Bool
}

func Open(dllPath, filter string, flags uint64) (*Source, error) {
	if err := Load(dllPath); err != nil {
		return nil, err
	}
	s := &Source{}
	s.paths.reload()
	h, err := open(filter, LayerNetwork, 0, flags)
	if err != nil {
		return nil, err
	}
	_ = setParam(h, ParamQueueLength, queueLenBoost)
	_ = setParam(h, ParamQueueSize, queueSizeMax)

	s.h = h
	s.paths.start()
	s.rd = s.NewReader()
	s.wr = s.NewWriter()
	return s, nil
}

func (s *Source) NewReader() packet.Reader {
	return &reader{
		s:     s,
		buf:   make([]byte, recvBufBytes),
		addrs: make([]Address, BatchMax),
		out:   make([]packet.Packet, 0, BatchMax),
	}
}

func (s *Source) NewWriter() packet.Writer {
	return &writer{
		s:     s,
		buf:   make([]byte, 0, recvBufBytes),
		addrs: make([]Address, 0, BatchMax),
	}
}

func (s *Source) Recv(ctx context.Context) ([]packet.Packet, error) { return s.rd.Recv(ctx) }

func (s *Source) Monitor() *Monitor { return s.paths.monitor }

func (s *Source) Send(pkts []packet.Packet) error {
	s.sending.Lock()
	defer s.sending.Unlock()
	return s.wr.Send(pkts)
}

func (s *Source) Close() error {
	if !s.closing.CompareAndSwap(false, true) {
		return nil
	}
	s.paths.monitor.ended.Store(time.Now().UnixMilli())
	close(s.paths.done)
	_ = shutdown(s.h, ShutdownBoth)
	s.gate.Lock()
	defer s.gate.Unlock()
	s.shut = true
	return closeHandle(s.h)
}

type reader struct {
	s     *Source
	buf   []byte
	addrs []Address
	out   []packet.Packet
}

func (r *reader) Recv(ctx context.Context) ([]packet.Packet, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.s.gate.RLock()
	if r.s.shut {
		r.s.gate.RUnlock()
		return nil, errShut
	}
	packetLen, addrCount, err := recvEx(r.s.h, r.buf, r.addrs)
	r.s.gate.RUnlock()
	if err != nil {
		return nil, err
	}
	out, err := splitBatch(r.buf[:packetLen], r.addrs[:addrCount], r.out[:0])
	if err != nil {
		return out, err
	}
	for _, p := range out {
		r.s.paths.observe(p)
	}
	r.out = out
	return out, nil
}

const sendBytesMax = 1 << 20

type writer struct {
	s      *Source
	buf    []byte
	addrs  []Address
	missed int
}

func (w *writer) Send(pkts []packet.Packet) error {
	var missed error
	for len(pkts) > 0 {
		n, size := 0, 0
		for n < len(pkts) && n < BatchMax && (n == 0 || size+len(pkts[n].Data) <= sendBytesMax) {
			size += len(pkts[n].Data)
			n++
		}
		if err := w.sendChunk(pkts[:n]); err == errNoInterface {
			missed = err
		} else if err != nil {
			return err
		}
		pkts = pkts[n:]
	}
	return missed
}

func (w *writer) Compose(fill func(dst []byte) ([]byte, bool)) (bool, bool) {
	start := len(w.buf)
	buf, ok := fill(w.buf)
	if !ok || len(buf) == start {
		return false, false
	}
	if w.address(packet.Packet{Data: buf[start:], Dir: packet.Inbound}) {
		w.buf = buf
	}
	return true, len(w.addrs)+w.missed >= BatchMax || len(w.buf) >= sendBytesMax
}

func (w *writer) address(p packet.Packet) bool {
	idx := path{p.IfIndex, p.SubIfIndex}
	if p.Dir == packet.Inbound {
		if idx.index == 0 {
			idx = w.s.paths.reply(p.Data)
		}
		if idx.index == 0 {
			w.missed++
			w.s.paths.monitor.missing.Add(1)
			w.s.paths.monitor.missingAt.Store(time.Now().UnixMilli())
			w.s.paths.monitor.rescan()
			return false
		}
		w.s.paths.monitor.bound.Add(1)
	}
	var a Address
	a.SetLayer(LayerNetwork)
	a.SetOutbound(p.Dir == packet.Outbound)
	a.SetIfIdx(idx.index)
	a.SetSubIfIdx(idx.sub)
	w.addrs = append(w.addrs, a)
	return true
}

func (w *writer) sendChunk(pkts []packet.Packet) error {
	for _, p := range pkts {
		if len(p.Data) != 0 && w.address(p) {
			w.buf = append(w.buf, p.Data...)
		}
	}
	return w.Flush()
}

func (w *writer) Flush() error {
	data, addrs, missed := w.buf, w.addrs, w.missed
	w.buf, w.addrs, w.missed = w.buf[:0], w.addrs[:0], 0
	w.s.gate.RLock()
	defer w.s.gate.RUnlock()
	if w.s.shut {
		return errShut
	}
	n, err := sendEx(w.s.h, data, addrs)
	if err == nil && n != uint(len(data)) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.s.paths.monitor.failed.Add(1)
		w.s.paths.monitor.failedAt.Store(time.Now().UnixMilli())
		return err
	}
	if missed > 0 {
		return errNoInterface
	}
	return nil
}

func splitBatch(buf []byte, addrs []Address, out []packet.Packet) ([]packet.Packet, error) {
	off := 0
	for i := range addrs {
		if off >= len(buf) {
			break
		}
		n, err := ipPacketLen(buf[off:])
		if err != nil {
			return out, err
		}
		if n == 0 || off+n > len(buf) {
			break
		}
		a := &addrs[i]
		pkt := buf[off : off+n]
		if needsChecksum(a, pkt) {
			calcChecksums(pkt)
		}
		dir := packet.Inbound
		if a.Outbound() {
			dir = packet.Outbound
		}
		out = append(out, packet.Packet{
			Data:       pkt,
			Dir:        dir,
			IfIndex:    a.IfIdx(),
			SubIfIndex: a.SubIfIdx(),
		})
		off += n
	}
	return out, nil
}

func needsChecksum(a *Address, pkt []byte) bool {
	if len(pkt) < 1 {
		return false
	}
	v6 := pkt[0]>>4 == 6
	if !v6 && !a.IPChecksumValid() {
		return true
	}
	var proto byte
	if v6 {
		if len(pkt) < 40 {
			return false
		}
		proto = pkt[6]
	} else {
		if len(pkt) < 20 {
			return false
		}
		proto = pkt[9]
	}
	switch proto {
	case 6:
		return !a.TCPChecksumValid()
	case 17:
		return !a.UDPChecksumValid()
	}
	return false
}

func ipPacketLen(b []byte) (int, error) {
	if len(b) < 1 {
		return 0, errShortIP
	}
	switch b[0] >> 4 {
	case 4:
		if len(b) < 20 {
			return 0, errShortIP
		}
		n := int(binary.BigEndian.Uint16(b[2:4]))
		head := int(b[0]&15) * 4
		if head < 20 || n < head {
			return 0, errShortIP
		}
		return n, nil
	case 6:
		if len(b) < 40 {
			return 0, errShortIP
		}
		return 40 + int(binary.BigEndian.Uint16(b[4:6])), nil
	default:
		return 0, errIPVersion
	}
}
