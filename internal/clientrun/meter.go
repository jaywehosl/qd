package clientrun

import (
	"time"

	"github.com/jaywehosl/qd/internal/clientdns"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/qcli"
)

const usageInterval = 15 * time.Second

func (c *Carried) meter(record clientstate.RecordUsage, speed func(uint64, uint64, time.Duration), say func(string, ...any)) {
	last := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	next := last.Add(usageInterval)
	spoken := last
	var windowUp, windowDown uint64
	var prev qcli.Counters
	var prevDNS clientdns.Stats
	for {
		var final bool
		select {
		case <-c.Ctx.Done():
			final = true
		case <-tick.C:
		}
		now := time.Now()
		got := c.Live.Stats()
		var dns clientdns.Stats
		if c.DNS != nil {
			dns = c.DNS.Stats()
		}
		span := now.Sub(last)
		if final || span < time.Millisecond {
			span = max(time.Second, span)
		}
		rate := func(n int64) int64 { return int64(float64(n)/span.Seconds() + 0.5) }
		up, down := delta(got.BytesOut, prev.BytesOut), delta(got.BytesIn, prev.BytesIn)
		s := clientstate.Sample{
			T:           now.Unix(),
			Up:          rate(up),
			Down:        rate(down),
			PktOut:      rate(delta(got.Out, prev.Out)),
			PktIn:       rate(delta(got.In, prev.In)),
			DNSQueries:  delta(dns.Queries, prevDNS.Queries),
			DNSCached:   delta(dns.Hits, prevDNS.Hits),
			DNSUpstream: delta(dns.Upstream, prevDNS.Upstream),
			Adblock:     delta(dns.Blocked, prevDNS.Blocked),
		}
		prev, prevDNS, last = got, dns, now
		flush := final || !now.Before(next)
		if flush {
			next = next.Add(usageInterval)
			if !next.After(now) {
				next = now.Add(usageInterval)
			}
		}
		if err := record(s, up, down, flush); err != nil {
			c.tell(say, "stats    saving usage: %v", err)
		}
		if final {
			return
		}
		if speed != nil {
			windowUp += uint64(up)
			windowDown += uint64(down)
			if now.Sub(spoken) >= 10*time.Second {
				if windowUp != 0 || windowDown != 0 {
					speed(windowUp, windowDown, now.Sub(spoken))
				}
				windowUp, windowDown, spoken = 0, 0, now
			}
		}
	}
}

func delta(now, before uint64) int64 {
	if now < before {
		return 0
	}
	return int64(now - before)
}
