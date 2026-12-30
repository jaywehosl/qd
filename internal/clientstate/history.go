package clientstate

import (
	"database/sql"
	"errors"
)

type Sample struct {
	T           int64 `json:"t"`
	Up          int64 `json:"up"`
	Down        int64 `json:"down"`
	PktOut      int64 `json:"pktOut"`
	PktIn       int64 `json:"pktIn"`
	DNSQueries  int64 `json:"dnsQueries"`
	DNSCached   int64 `json:"dnsCached"`
	DNSUpstream int64 `json:"dnsUpstream"`
	Adblock     int64 `json:"adblock"`
}

const sampleKeep = 3900

func (s Sample) Quiet() bool {
	return s.Up == 0 && s.Down == 0 && s.PktOut == 0 && s.PktIn == 0 &&
		s.DNSQueries == 0 && s.DNSCached == 0 && s.DNSUpstream == 0 && s.Adblock == 0
}

type usageBatch struct {
	generation uint64
	up, down   int64
	samples    map[int64]Sample
	pruned     int64
}

type RecordUsage func(s Sample, up, down int64, flush bool) error

func (d *DB) Recorder() RecordUsage {
	d.usageMu.Lock()
	gen := d.usage.generation
	d.usageMu.Unlock()
	return func(s Sample, up, down int64, flush bool) error {
		d.usageMu.Lock()
		defer d.usageMu.Unlock()
		b := &d.usage
		if gen != b.generation {
			return nil
		}
		b.up += up
		b.down += down
		if !s.Quiet() {
			if b.samples == nil {
				b.samples = make(map[int64]Sample)
			}
			peak(&s, b.samples[s.T])
			b.samples[s.T] = s
			if len(b.samples) > sampleKeep {
				for t := range b.samples {
					if t <= s.T-sampleKeep {
						delete(b.samples, t)
					}
				}
			}
		}
		if flush {
			return d.flushUsage()
		}
		return nil
	}
}

func (d *DB) flushUsage() error {
	b := &d.usage
	if b.up == 0 && b.down == 0 && len(b.samples) == 0 {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if b.up != 0 || b.down != 0 {
		if _, err = tx.Exec(`INSERT INTO traffic (id, up, down) VALUES (1, ?, ?)
			ON CONFLICT(id) DO UPDATE SET up = traffic.up + excluded.up, down = traffic.down + excluded.down`, b.up, b.down); err != nil {
			return err
		}
	}
	pruned := b.pruned
	if len(b.samples) != 0 {
		stmt, err := tx.Prepare(`INSERT INTO samples
			(t, up, down, pkt_out, pkt_in, dns_queries, dns_cached, dns_upstream, adblock)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(t) DO UPDATE SET
				up=max(up,excluded.up), down=max(down,excluded.down),
				pkt_out=max(pkt_out,excluded.pkt_out), pkt_in=max(pkt_in,excluded.pkt_in),
				dns_queries=max(dns_queries,excluded.dns_queries), dns_cached=max(dns_cached,excluded.dns_cached),
				dns_upstream=max(dns_upstream,excluded.dns_upstream), adblock=max(adblock,excluded.adblock)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		var latest int64
		for _, s := range b.samples {
			if _, err = stmt.Exec(s.T, s.Up, s.Down, s.PktOut, s.PktIn, s.DNSQueries, s.DNSCached, s.DNSUpstream, s.Adblock); err != nil {
				return err
			}
			latest = max(latest, s.T)
		}
		if latest-pruned >= 60 || latest < pruned {
			if _, err = tx.Exec(`DELETE FROM samples WHERE t < ?`, latest-sampleKeep); err != nil {
				return err
			}
			pruned = latest
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	b.up, b.down, b.pruned = 0, 0, pruned
	clear(b.samples)
	return nil
}

func (d *DB) Samples(since, until int64, points int) ([]Sample, error) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	rows, err := d.sql.Query(`
		SELECT t, up, down, pkt_out, pkt_in, dns_queries, dns_cached, dns_upstream, adblock
		  FROM samples WHERE t >= ? AND t < ? ORDER BY t`, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	raw := []Sample{}
	for rows.Next() {
		var s Sample
		if err := rows.Scan(&s.T, &s.Up, &s.Down, &s.PktOut, &s.PktIn,
			&s.DNSQueries, &s.DNSCached, &s.DNSUpstream, &s.Adblock); err != nil {
			return nil, err
		}
		raw = append(raw, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for t, s := range d.usage.samples {
		if t >= since && t < until {
			raw = append(raw, s)
		}
	}

	if points < 1 {
		points = 1
	}
	return bucketByTime(raw, since, until, points), nil
}

func bucketByTime(raw []Sample, since, until int64, points int) []Sample {
	if len(raw) == 0 {
		return []Sample{}
	}
	first := raw[0].T
	for _, s := range raw[1:] {
		first = min(first, s.T)
	}
	since = max(since, first)

	span := until - since
	if span < 1 {
		span = 1
	}
	width := (span + int64(points) - 1) / int64(points)
	count := int((span + width - 1) / width)

	out := make([]Sample, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, Sample{T: since + int64(i)*width})
	}

	for _, s := range raw {
		i := int((s.T - since) / width)
		if i < 0 || i >= len(out) {
			continue
		}
		peak(&out[i], s)
	}
	return out
}

func peak(dst *Sample, s Sample) {
	dst.Up = max(dst.Up, s.Up)
	dst.Down = max(dst.Down, s.Down)
	dst.PktOut = max(dst.PktOut, s.PktOut)
	dst.PktIn = max(dst.PktIn, s.PktIn)
	dst.DNSQueries = max(dst.DNSQueries, s.DNSQueries)
	dst.DNSCached = max(dst.DNSCached, s.DNSCached)
	dst.DNSUpstream = max(dst.DNSUpstream, s.DNSUpstream)
	dst.Adblock = max(dst.Adblock, s.Adblock)
}

func (d *DB) Traffic() (up, down int64, err error) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	err = d.sql.QueryRow(`SELECT up, down FROM traffic WHERE id = 1`).Scan(&up, &down)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	return up + d.usage.up, down + d.usage.down, nil
}
