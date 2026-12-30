package store

import (
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/jaywehosl/qd/internal/blocklist"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
)

var ErrNotFound = errors.New("store: no such row")

var ErrExitEntrypoint = fault.New(fault.ExitEntry, "an exit node's entrypoint cannot be given to a group: clients would be handed its address and authorized on it")

func (d *DB) SelfNode(want netstate.Node, address string, now int64) (netstate.Node, error) {
	rows, err := d.Nodes()
	if err != nil {
		return netstate.Node{}, err
	}
	if want.UUID != "" {
		for _, n := range rows {
			if n.UUID == want.UUID {
				return d.settle(n, want, now)
			}
		}
	}
	if want.ID > 0 {
		for _, n := range rows {
			if n.ID == want.ID && (n.UUID == "" || n.UUID == want.UUID) {
				n.UUID = want.UUID
				return d.settle(n, want, now)
			}
		}
	}
	for _, n := range rows {
		if n.Address == address || (want.Address != "" && n.Address == want.Address) {
			return d.settle(n, want, now)
		}
	}

	taken := map[string]bool{}
	for _, n := range rows {
		taken[n.Tag] = true
	}
	fresh := want
	if fresh.Address == "" {
		fresh.Address = address
	}
	if fresh.Port == 0 {
		fresh.Port = DefaultPort
	}
	if fresh.Role == "" {
		fresh.Role = netstate.RoleIngress
	}
	if fresh.Tag == "" {
		fresh.Tag = netstate.PickName(fresh.Role, taken)
	}
	fresh.Enable = true
	id, err := d.SaveNode(fresh, now)
	if err != nil {
		return netstate.Node{}, err
	}
	fresh.ID = id
	return fresh, nil
}

func (d *DB) SelfEntrypoint(self netstate.Node, now int64) error {
	held, err := d.Entrypoints()
	if err != nil {
		return err
	}
	for _, e := range held {
		if e.NodeID == self.ID {
			return nil
		}
	}
	_, err = d.SaveEntrypoint(netstate.Entrypoint{
		NodeID: self.ID,
		Port:   self.Port,
		Remark: self.Tag,
		Enable: true,
	}, now)
	return err
}

const DefaultPort = 51820

func (d *DB) Nodes() ([]netstate.Node, error) {
	out := []netstate.Node{}
	err := scan(d.query(), `SELECT `+d.identityColumn()+`, id, tag, address, port, role, enable, uuid, dns_primary, dns_secondary, authority, cert_path, key_path, nat_slot FROM nodes ORDER BY id`,
		func(r *sql.Rows) error {
			var n netstate.Node
			if err := r.Scan(&n.UID, &n.ID, &n.Tag, &n.Address, &n.Port, &n.Role, &n.Enable, &n.UUID,
				&n.DNSPrimary, &n.DNSSecondary, &n.Authority, &n.CertPath, &n.KeyPath, &n.NATSlot); err != nil {
				return err
			}
			out = append(out, n)
			return nil
		})
	return out, err
}

func (d *DB) nameNode(n netstate.Node) netstate.Node {
	held, err := d.Nodes()
	if err != nil {
		return n
	}

	taken := map[string]bool{}
	var before netstate.Node
	found := false
	for _, other := range held {
		if other.ID == n.ID && n.ID != 0 {
			before, found = other, true
			continue
		}
		if other.Tag != "" {
			taken[other.Tag] = true
		}
	}

	if n.Tag != "" && (!found || before.Role == n.Role || (n.Tag != before.Tag && !taken[n.Tag])) {
		return n
	}

	if picked := netstate.NameFor(n.Role, taken, n.UUID+n.Address); picked != "" {
		n.Tag = picked
	}
	return n
}

func (d *DB) SavePanelNode(n netstate.Node, now int64) (int, error) {
	var id int
	err := d.transact(func(local *DB) error {
		var e error
		id, e = local.savePanelNode(n, now)
		return e
	})
	return id, err
}

func (local *DB) savePanelNode(n netstate.Node, now int64) (int, error) {
	tx := local.tx
	n.Authority = n.TLSAuthority()
	if n.ID > 0 {
		var uid string
		if err := tx.QueryRow("SELECT uid FROM nodes WHERE id=?", n.ID).Scan(&uid); err != nil {
			return 0, ErrNotFound
		}
		if n.UID != uid {
			return 0, fault.New(fault.Identity, "node identity changed")
		}
	}
	n = local.nameNode(n)
	id, err := local.saveNamedNode(n, now)
	if err != nil {
		return 0, err
	}
	if n.ID == 0 {
		_, err = local.SaveEntrypoint(netstate.Entrypoint{UID: legacyID(n.UID, "initial-entrypoint", 0, ""), NodeID: id, Port: n.Port, Remark: n.Tag, Enable: true}, now)
		if err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (d *DB) SaveNode(n netstate.Node, now int64) (int, error) {
	return d.saveNamedNode(d.nameNode(n), now)
}

func (d *DB) saveNamedNode(n netstate.Node, now int64) (int, error) {
	slot, err := d.slotFor(n)
	if err != nil {
		return 0, err
	}
	n.NATSlot = slot

	if n.ID == 0 {
		res, err := d.query().Exec(
			`INSERT INTO nodes (uid, tag, address, port, role, enable, uuid, dns_primary, dns_secondary, authority, cert_path, key_path, nat_slot, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			identity(n.UID), n.Tag, n.Address, n.Port, string(n.Role), n.Enable, n.UUID,
			n.DNSPrimary, n.DNSSecondary, n.Authority, n.CertPath, n.KeyPath, n.NATSlot, now)
		if err != nil {
			return 0, err
		}
		id, err := res.LastInsertId()
		return int(id), err
	}

	res, err := d.query().Exec(
		`UPDATE nodes SET tag = ?, address = ?, port = ?, role = ?, enable = ?, uuid = ?,
		        dns_primary = ?, dns_secondary = ?, authority = ?, cert_path = ?, key_path = ?, nat_slot = ?,
		        retired = CASE WHEN ? THEN 0 ELSE retired END, retirement_ref = CASE WHEN ? THEN '' ELSE retirement_ref END WHERE id = ?`,
		n.Tag, n.Address, n.Port, string(n.Role), n.Enable, n.UUID,
		n.DNSPrimary, n.DNSSecondary, n.Authority, n.CertPath, n.KeyPath, n.NATSlot, n.Enable, n.Enable, n.ID)
	if err != nil {
		return 0, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		if err := d.InsertNodeAt(n, now); err != nil {
			return 0, err
		}
	}
	return n.ID, d.alignEntrypoints(n, now)
}

func (d *DB) alignEntrypoints(n netstate.Node, now int64) error {
	if n.ID == 0 || n.Port <= 0 {
		return nil
	}
	held, err := d.Entrypoints()
	if err != nil {
		return err
	}
	for _, e := range held {
		if e.NodeID != n.ID || (e.Port == n.Port && e.Remark == n.Tag) {
			continue
		}
		e.Port, e.Remark = n.Port, n.Tag
		if _, err := d.SaveEntrypoint(e, now); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) InsertNodeAt(n netstate.Node, now int64) error {
	slot, err := d.slotFor(n)
	if err != nil {
		return err
	}
	n.NATSlot = slot
	_, err = d.query().Exec(
		`INSERT INTO nodes (uid, id, tag, address, port, role, enable, uuid, dns_primary, dns_secondary, authority, cert_path, key_path, nat_slot, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		identity(n.UID), n.ID, n.Tag, n.Address, n.Port, string(n.Role), n.Enable, n.UUID,
		n.DNSPrimary, n.DNSSecondary, n.Authority, n.CertPath, n.KeyPath, n.NATSlot, now)
	return err
}

func (d *DB) Entrypoints() ([]netstate.Entrypoint, error) {
	out := []netstate.Entrypoint{}
	err := scan(d.query(), `SELECT `+d.identityColumn()+`, id, node_id, port, remark, enable FROM entrypoints ORDER BY id`,
		func(r *sql.Rows) error {
			var e netstate.Entrypoint
			if err := r.Scan(&e.UID, &e.ID, &e.NodeID, &e.Port, &e.Remark, &e.Enable); err != nil {
				return err
			}
			out = append(out, e)
			return nil
		})
	return out, err
}

func (d *DB) SaveEntrypoint(e netstate.Entrypoint, now int64) (int, error) {
	if e.ID == 0 {
		res, err := d.query().Exec(
			`INSERT INTO entrypoints (uid, node_id, port, remark, enable, created_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			identity(e.UID), e.NodeID, e.Port, e.Remark, e.Enable, now)
		if err != nil {
			return 0, err
		}
		id, err := res.LastInsertId()
		return int(id), err
	}

	res, err := d.query().Exec(
		`UPDATE entrypoints SET node_id = ?, port = ?, remark = ?, enable = ? WHERE id = ?`,
		e.NodeID, e.Port, e.Remark, e.Enable, e.ID)
	if err != nil {
		return 0, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return 0, ErrNotFound
	}
	return e.ID, nil
}

func (d *DB) Clients() ([]netstate.Client, error) {
	out := []netstate.Client{}
	err := scan(d.query(), `SELECT `+d.identityColumn()+`, id, tag, uuid, COALESCE(group_id, 0), enable, expiry_at, comment, admin, device_limit, allow_exit, created_at FROM clients ORDER BY id`,
		func(r *sql.Rows) error {
			var c netstate.Client
			if err := r.Scan(&c.UID, &c.ID, &c.Tag, &c.UUID, &c.GroupID, &c.Enable, &c.ExpiryAt, &c.Comment, &c.Admin, &c.DeviceLimit, &c.AllowExit, &c.CreatedAt); err != nil {
				return err
			}
			out = append(out, c)
			return nil
		})
	return out, err
}

func (d *DB) SaveClient(c netstate.Client, now int64) (int, error) {
	group := any(nil)
	if c.GroupID != 0 {
		group = c.GroupID
	}

	if c.ID == 0 {
		res, err := d.query().Exec(
			`INSERT INTO clients (uid, tag, uuid, group_id, enable, expiry_at, comment, admin, device_limit, allow_exit, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			identity(c.UID), c.Tag, c.UUID, group, c.Enable, c.ExpiryAt, c.Comment, c.Admin, c.DeviceLimit, c.AllowExit, now)
		if err != nil {
			return 0, err
		}
		id, err := res.LastInsertId()
		return int(id), err
	}

	res, err := d.query().Exec(
		`UPDATE clients SET tag = ?, uuid = CASE WHEN ? = '' THEN uuid ELSE ? END,
		        group_id = ?, enable = ?, expiry_at = ?, comment = ?, admin = ?, device_limit = ?, allow_exit = ?
		  WHERE id = ?`,
		c.Tag, c.UUID, c.UUID, group, c.Enable, c.ExpiryAt, c.Comment, c.Admin, c.DeviceLimit, c.AllowExit, c.ID)
	if err != nil {
		return 0, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return 0, ErrNotFound
	}
	return c.ID, nil
}

func (d *DB) Groups() ([]netstate.Group, error) {
	out := []netstate.Group{}
	err := scan(d.query(), `SELECT `+d.identityColumn()+`, id, tag, allow_exit, device_limit, allow_dev, allow_core FROM groups ORDER BY id`,
		func(r *sql.Rows) error {
			var g netstate.Group
			if err := r.Scan(&g.UID, &g.ID, &g.Tag, &g.AllowExit, &g.DeviceLimit, &g.AllowDev, &g.AllowCore); err != nil {
				return err
			}
			out = append(out, g)
			return nil
		})
	if err != nil {
		return nil, err
	}

	members := map[int][]int{}
	if err := scan(d.query(), `SELECT group_id, entrypoint_id FROM group_entrypoints ORDER BY group_id, entrypoint_id`,
		func(r *sql.Rows) error {
			var group, entry int
			if err := r.Scan(&group, &entry); err != nil {
				return err
			}
			members[group] = append(members[group], entry)
			return nil
		}); err != nil {
		return nil, err
	}
	for i := range out {
		ids := members[out[i].ID]
		if ids == nil {
			ids = []int{}
		}
		out[i].EntrypointIDs = ids
	}
	return out, nil
}

func (d *DB) SaveGroup(g netstate.Group, now int64) (int, error) {
	var id int
	err := d.transact(func(local *DB) error {
		var e error
		id, e = local.saveGroup(g, now)
		return e
	})
	return id, err
}

func (d *DB) saveGroup(g netstate.Group, now int64) (int, error) {
	tx := d.tx
	id := g.ID
	if id == 0 {
		res, err := tx.Exec(
			`INSERT INTO groups (uid, tag, allow_exit, device_limit, allow_dev, allow_core, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			identity(g.UID), g.Tag, g.AllowExit, g.DeviceLimit, g.AllowDev, g.AllowCore, now)
		if err != nil {
			return 0, err
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return 0, err
		}
		id = int(newID)
	} else {
		res, err := tx.Exec(`UPDATE groups SET tag = ?, allow_exit = ?, device_limit = ?, allow_dev = ?, allow_core = ? WHERE id = ?`,
			g.Tag, g.AllowExit, g.DeviceLimit, g.AllowDev, g.AllowCore, id)
		if err != nil {
			return 0, err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return 0, ErrNotFound
		}
	}

	if _, err := tx.Exec(`DELETE FROM group_entrypoints WHERE group_id = ?`, id); err != nil {
		return 0, err
	}
	for _, entry := range g.EntrypointIDs {
		var role string
		err := tx.QueryRow(
			`SELECT n.role FROM entrypoints e JOIN nodes n ON n.id = e.node_id WHERE e.id = ?`,
			entry).Scan(&role)
		if err == nil && role == string(netstate.RoleEgress) {
			return 0, ErrExitEntrypoint
		}
		if _, err := tx.Exec(
			`INSERT INTO group_entrypoints (group_id, entrypoint_id) VALUES (?, ?)`, id, entry); err != nil {
			return 0, err
		}
	}
	return id, nil
}

type NetworkSettings struct {
	RefreshMinutes   int    `json:"refreshMinutes"`
	DNSPrimary       string `json:"dnsPrimary"`
	DNSSecondary     string `json:"dnsSecondary"`
	DNSCache         int    `json:"dnsCache"`
	DNSMinTTL        int    `json:"dnsMinTtl"`
	DNSMaxTTL        int    `json:"dnsMaxTtl"`
	DNSStale         int    `json:"dnsStale"`
	MTU              int    `json:"mtu"`
	StatsSeconds     int    `json:"statsSeconds"`
	Pool             string `json:"pool"`
	BrutalMbit       int    `json:"brutalMbit"`
	BBRProfile       string `json:"bbrProfile"`
	IPv6             bool   `json:"ipv6"`
	MaxStreams       int    `json:"maxStreams"`
	StreamWindow     int    `json:"streamWindowKb"`
	MaxStreamWindow  int    `json:"maxStreamWindowKb"`
	ConnWindow       int    `json:"connWindowKb"`
	MaxConnWindow    int    `json:"maxConnWindowKb"`
	IdleSeconds      int    `json:"idleSeconds"`
	KeepAliveSeconds int    `json:"keepAliveSeconds"`
	SocketBuffer     int    `json:"socketBufferKb"`
	BlockTier        string `json:"blockTier"`
	BlockTIF         bool   `json:"blockTif"`
	ECHName          string `json:"echName"`
	ECHSecret        string `json:"echSecret"`
	ClientVersion    string `json:"clientVersion"`
	ClientReleases   string `json:"clientReleases"`
}

func RestartFields(was, now NetworkSettings) string {
	moved := []string{}
	for _, item := range []struct {
		name string
		same bool
	}{
		{"stats_seconds", was.StatsSeconds == now.StatsSeconds},
		{"pool", was.Pool == now.Pool},
		{"brutal_mbit", was.BrutalMbit == now.BrutalMbit},
		{"bbr_profile", was.BBRProfile == now.BBRProfile},
		{"ipv6", was.IPv6 == now.IPv6},
		{"socket_buffer", was.SocketBuffer == now.SocketBuffer},
		{"max_streams", was.MaxStreams == now.MaxStreams},
		{"stream_window", was.StreamWindow == now.StreamWindow},
		{"max_stream_window", was.MaxStreamWindow == now.MaxStreamWindow},
		{"conn_window", was.ConnWindow == now.ConnWindow},
		{"max_conn_window", was.MaxConnWindow == now.MaxConnWindow},
		{"idle_seconds", was.IdleSeconds == now.IdleSeconds},
		{"keepalive_seconds", was.KeepAliveSeconds == now.KeepAliveSeconds},
	} {
		if !item.same {
			moved = append(moved, item.name)
		}
	}
	return strings.Join(moved, ", ")
}

func defaultNetworkSettings() NetworkSettings {
	return NetworkSettings{
		RefreshMinutes:   480,
		DNSPrimary:       "1.1.1.1",
		DNSSecondary:     "8.8.8.8",
		DNSCache:         4096,
		DNSMinTTL:        60,
		DNSMaxTTL:        3600,
		DNSStale:         60,
		MTU:              1500,
		StatsSeconds:     5,
		Pool:             "10.7.0.0/16",
		BBRProfile:       "standard",
		MaxStreams:       65536,
		StreamWindow:     512,
		MaxStreamWindow:  16384,
		ConnWindow:       98304,
		MaxConnWindow:    98304,
		IdleSeconds:      90,
		KeepAliveSeconds: 15,
		SocketBuffer:     2048,
		BlockTier:        blocklist.Usual,
	}
}

func (d *DB) migrateWindows() error {
	return d.transact(func(local *DB) error {
		var version int
		if err := local.tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 0 {
			return err
		}
		s, err := local.NetworkSettings()
		if err != nil {
			return err
		}
		if _, err = local.tx.Exec(`UPDATE network SET stream_window=?, max_stream_window=?, conn_window=?, max_conn_window=? WHERE id=1`,
			s.StreamWindow, s.MaxStreamWindow, s.ConnWindow, s.MaxConnWindow); err != nil {
			return err
		}
		_, err = local.tx.Exec("PRAGMA user_version=1")
		return err
	})
}

func (d *DB) NetworkSettings() (NetworkSettings, error) {
	out := defaultNetworkSettings()
	err := d.query().QueryRow(
		`SELECT refresh_minutes, dns_primary, dns_secondary, dns_cache, dns_min_ttl,
		        dns_max_ttl, dns_stale, mtu, stats_seconds, pool, brutal_mbit, bbr_profile,
		        max_streams, stream_window, max_stream_window, conn_window, max_conn_window,
		        idle_seconds, keepalive_seconds, socket_buffer, block_tier, block_tif, ech_name, ech_secret,
		        client_version, client_releases, ipv6
		 FROM network WHERE id = 1`).Scan(
		&out.RefreshMinutes, &out.DNSPrimary, &out.DNSSecondary,
		&out.DNSCache, &out.DNSMinTTL, &out.DNSMaxTTL, &out.DNSStale,
		&out.MTU, &out.StatsSeconds, &out.Pool, &out.BrutalMbit, &out.BBRProfile, &out.MaxStreams, &out.StreamWindow, &out.MaxStreamWindow,
		&out.ConnWindow, &out.MaxConnWindow, &out.IdleSeconds, &out.KeepAliveSeconds,
		&out.SocketBuffer, &out.BlockTier, &out.BlockTIF, &out.ECHName, &out.ECHSecret,
		&out.ClientVersion, &out.ClientReleases, &out.IPv6)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultNetworkSettings(), nil
	}
	if err == nil && out.MaxStreamWindow == 6144 &&
		(out.StreamWindow == 2048 && out.ConnWindow == 3072 && out.MaxConnWindow == 15360 ||
			out.StreamWindow == 512 && out.ConnWindow == 98304 && out.MaxConnWindow == 98304) {
		var version int
		if err = d.query().QueryRow("PRAGMA user_version").Scan(&version); err == nil && version == 0 {
			defaults := defaultNetworkSettings()
			out.StreamWindow, out.MaxStreamWindow = defaults.StreamWindow, defaults.MaxStreamWindow
			out.ConnWindow, out.MaxConnWindow = defaults.ConnWindow, defaults.MaxConnWindow
		}
	}
	return out.sane(), err
}

func (s NetworkSettings) sane() NetworkSettings {
	fallback := defaultNetworkSettings()

	if s.RefreshMinutes < 1 {
		s.RefreshMinutes = fallback.RefreshMinutes
	}
	if s.RefreshMinutes > 1440 {
		s.RefreshMinutes = 1440
	}
	if !blocklist.KnownTier(s.BlockTier) {
		s.BlockTier = ""
	}
	if s.DNSPrimary == "" && s.DNSSecondary == "" {
		s.DNSPrimary, s.DNSSecondary = fallback.DNSPrimary, fallback.DNSSecondary
	}
	if s.DNSCache < 1 {
		s.DNSCache = fallback.DNSCache
	}
	if s.DNSCache > 1_000_000 {
		s.DNSCache = 1_000_000
	}
	if s.DNSMinTTL < 0 {
		s.DNSMinTTL = 0
	}
	if s.DNSMaxTTL < 1 {
		s.DNSMaxTTL = fallback.DNSMaxTTL
	}
	if s.DNSMaxTTL < s.DNSMinTTL {
		s.DNSMaxTTL = s.DNSMinTTL
	}
	if s.DNSStale < 0 {
		s.DNSStale = 0
	}
	if s.MTU < 576 || s.MTU > 9000 {
		s.MTU = fallback.MTU
	}
	if s.StatsSeconds < 0 {
		s.StatsSeconds = 0
	}
	if s.Pool == "" {
		s.Pool = fallback.Pool
	}
	if s.MaxStreams < 16 {
		s.MaxStreams = fallback.MaxStreams
	}
	if s.StreamWindow < 64 {
		s.StreamWindow = fallback.StreamWindow
	}
	if s.MaxStreamWindow < s.StreamWindow {
		s.MaxStreamWindow = s.StreamWindow
	}
	if s.ConnWindow < 64 {
		s.ConnWindow = fallback.ConnWindow
	}
	if s.MaxConnWindow < s.ConnWindow {
		s.MaxConnWindow = s.ConnWindow
	}
	if s.IdleSeconds < 5 {
		s.IdleSeconds = fallback.IdleSeconds
	}
	if s.KeepAliveSeconds < 1 || s.KeepAliveSeconds >= s.IdleSeconds {
		s.KeepAliveSeconds = s.IdleSeconds / 2
	}
	if s.SocketBuffer < 256 {
		s.SocketBuffer = fallback.SocketBuffer
	}
	if s.BrutalMbit < 0 {
		s.BrutalMbit = 0
	}
	switch s.BBRProfile {
	case "conservative", "standard", "aggressive":
	default:
		s.BBRProfile = fallback.BBRProfile
	}
	s.ECHName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.ECHName), "."))
	s.ClientVersion = strings.TrimSpace(s.ClientVersion)
	return s
}

func HostName(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func (s NetworkSettings) validateEdit() error {
	switch {
	case s.DNSMinTTL > s.DNSMaxTTL:
		return fault.Errorf(fault.DNSRange, "dnsMinTtl exceeds dnsMaxTtl")
	case s.StreamWindow > s.MaxStreamWindow:
		return fault.Errorf(fault.StreamRange, "streamWindowKb exceeds maxStreamWindowKb")
	case s.ConnWindow > s.MaxConnWindow:
		return fault.Errorf(fault.ConnRange, "connWindowKb exceeds maxConnWindowKb")
	case s.KeepAliveSeconds >= s.IdleSeconds:
		return fault.Errorf(fault.IdleRange, "keepAliveSeconds must be less than idleSeconds")
	case strings.TrimSpace(s.DNSPrimary) == "" && strings.TrimSpace(s.DNSSecondary) == "":
		return fault.Errorf(fault.MissingDNS, "at least one DNS server is required")
	case strings.TrimSpace(s.Pool) == "":
		return fault.Errorf(fault.MissingPool, "address pool is required")
	}
	effective := s.sane()
	s.ECHName, s.ClientVersion = effective.ECHName, effective.ClientVersion
	if s != effective {
		return fault.Errorf(fault.Settings, "network setting outside the supported range")
	}
	return nil
}

func (d *DB) SaveNetworkSettings(s NetworkSettings) error {
	s = s.sane()
	if s.ECHName != "" && !HostName(s.ECHName) {
		return fault.Errorf(fault.ECH, "ECH public name %q is not a host name like example.com", s.ECHName)
	}
	if s.ClientVersion != "" && !slices.Contains(strings.Split(s.ClientReleases, "\n"), s.ClientVersion) {
		return fault.Errorf(fault.Version, "client version %q is not among the known releases", s.ClientVersion)
	}
	res, err := d.query().Exec(
		`UPDATE network SET refresh_minutes = ?, dns_primary = ?, dns_secondary = ?,
		        dns_cache = ?, dns_min_ttl = ?, dns_max_ttl = ?, dns_stale = ?,
		        mtu = ?, stats_seconds = ?,
		        pool = ?, brutal_mbit = ?, bbr_profile = ?, max_streams = ?, stream_window = ?,
		        max_stream_window = ?, conn_window = ?, max_conn_window = ?,
		        idle_seconds = ?, keepalive_seconds = ?, socket_buffer = ?, block_tier = ?, block_tif = ?,
		        ech_name = ?, ech_secret = ?, client_version = ?, client_releases = ?, ipv6 = ?
		 WHERE id = 1`,
		s.RefreshMinutes, s.DNSPrimary, s.DNSSecondary,
		s.DNSCache, s.DNSMinTTL, s.DNSMaxTTL, s.DNSStale,
		s.MTU, s.StatsSeconds, s.Pool, s.BrutalMbit, s.BBRProfile,
		s.MaxStreams, s.StreamWindow, s.MaxStreamWindow, s.ConnWindow, s.MaxConnWindow,
		s.IdleSeconds, s.KeepAliveSeconds, s.SocketBuffer, s.BlockTier, s.BlockTIF,
		s.ECHName, s.ECHSecret, s.ClientVersion, s.ClientReleases, s.IPv6)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

type DNSRecord struct {
	UID     string `json:"uid,omitempty"`
	ID      int    `json:"id"`
	Suffix  string `json:"suffix"`
	V4      string `json:"v4"`
	V6      string `json:"v6"`
	Comment string `json:"comment"`
	Enable  bool   `json:"enable"`
	Allow   bool   `json:"allow"`
}

func (d *DB) DNSRecords() ([]DNSRecord, error) {
	out := []DNSRecord{}
	err := scan(d.query(), `SELECT `+d.identityColumn()+`, id, suffix, v4, v6, comment, enable, allow FROM dns_records ORDER BY suffix`,
		func(r *sql.Rows) error {
			var rec DNSRecord
			if err := r.Scan(&rec.UID, &rec.ID, &rec.Suffix, &rec.V4, &rec.V6, &rec.Comment, &rec.Enable, &rec.Allow); err != nil {
				return err
			}
			out = append(out, rec)
			return nil
		})
	return out, err
}

var ErrEmptyRecord = fault.New(fault.EmptyDNS, "a record needs a name and at least one address")

func (d *DB) SaveDNSRecord(rec DNSRecord) (int, error) {
	rec.Suffix = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rec.Suffix), "*.")))
	rec.V4 = strings.TrimSpace(rec.V4)
	rec.V6 = strings.TrimSpace(rec.V6)
	if rec.Allow {
		rec.V4, rec.V6 = "", ""
	}
	if rec.Suffix == "" || (!rec.Allow && rec.V4 == "" && rec.V6 == "") {
		return 0, ErrEmptyRecord
	}
	if rec.V4 != "" {
		addr, err := netip.ParseAddr(rec.V4)
		if err != nil || !addr.Is4() {
			return 0, fault.Errorf(fault.BadAddress, "%q is not an ipv4 address", rec.V4)
		}
	}
	if rec.V6 != "" {
		addr, err := netip.ParseAddr(rec.V6)
		if err != nil || addr.Is4() {
			return 0, fault.Errorf(fault.BadAddress, "%q is not an ipv6 address", rec.V6)
		}
	}

	if rec.ID > 0 {
		res, err := d.query().Exec(
			`UPDATE dns_records SET suffix = ?, v4 = ?, v6 = ?, comment = ?, enable = ?, allow = ? WHERE id = ?`,
			rec.Suffix, rec.V4, rec.V6, rec.Comment, rec.Enable, rec.Allow, rec.ID)
		if err != nil {
			return 0, err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return 0, ErrNotFound
		}
		return rec.ID, nil
	}

	err := d.query().QueryRow(
		`INSERT INTO dns_records (id,uid, suffix, v4, v6, comment, enable, allow) VALUES ((SELECT COALESCE(MAX(id),0)+1 FROM dns_records),?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(suffix) DO NOTHING RETURNING id`,
		identity(rec.UID), rec.Suffix, rec.V4, rec.V6, rec.Comment, rec.Enable, rec.Allow).Scan(&rec.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fault.Errorf(fault.DuplicateDNS, "DNS record for %s already exists", rec.Suffix)
	}
	return rec.ID, err
}

func (d *DB) settle(held, want netstate.Node, now int64) (netstate.Node, error) {
	before := held
	if held.UUID == "" {
		held.UUID = want.UUID
	}
	if want.Authority != "" {
		held.Authority = want.Authority
	}
	if want.CertPath != "" {
		held.CertPath = want.CertPath
	}
	if want.KeyPath != "" {
		held.KeyPath = want.KeyPath
	}
	if held.NATSlot < 0 && want.NATSlot >= 0 {
		held.NATSlot = want.NATSlot
	}
	if held == before {
		return held, nil
	}
	if _, err := d.SaveNode(held, now); err != nil {
		return netstate.Node{}, err
	}
	return held, nil
}

func (d *DB) deleteRow(table string, id int) error {
	res, err := d.query().Exec(`DELETE FROM `+table+` WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (d *DB) DeleteNode(id int) error { return d.deleteRow("nodes", id) }

func (d *DB) DeleteEntrypoint(id int) error { return d.deleteRow("entrypoints", id) }

func (d *DB) DeleteClient(id int) error {
	return d.transact(func(local *DB) error {
		if err := local.deleteRow("clients", id); err != nil {
			return err
		}
		for _, table := range localTables {
			if _, err := local.tx.Exec("DELETE FROM "+table+" WHERE client_id=?", id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *DB) DeleteGroup(id int) error { return d.deleteRow("groups", id) }

func (d *DB) DeleteDNSRecord(id int) error { return d.deleteRow("dns_records", id) }

var ErrNoNATSlot = fault.Errorf(fault.NoSlot, "every one of the %d address slots for IPv6-only sites is taken", netstate.NATSlots)

func (d *DB) slotFor(n netstate.Node) (int, error) {
	rows, err := d.Nodes()
	if err != nil {
		return -1, err
	}
	used := map[int]bool{}
	for _, other := range rows {
		if n.ID != 0 && other.ID == n.ID {
			if other.NATSlot >= 0 && other.NATSlot < netstate.NATSlots {
				return other.NATSlot, nil
			}
			continue
		}
		if other.NATSlot >= 0 {
			used[other.NATSlot] = true
		}
	}
	if n.NATSlot >= 0 && n.NATSlot < netstate.NATSlots && !used[n.NATSlot] {
		return n.NATSlot, nil
	}
	for slot := 0; slot < netstate.NATSlots; slot++ {
		if !used[slot] {
			return slot, nil
		}
	}
	return -1, ErrNoNATSlot
}

func (d *DB) settleSlots() {
	rows, err := d.Nodes()
	if err != nil {
		return
	}
	used := map[int]bool{}
	for _, n := range rows {
		if n.NATSlot >= 0 {
			used[n.NATSlot] = true
		}
	}
	for _, n := range rows {
		if n.NATSlot >= 0 {
			continue
		}
		for slot := 0; slot < netstate.NATSlots; slot++ {
			if !used[slot] {
				used[slot] = true
				d.query().Exec(`UPDATE nodes SET nat_slot = ? WHERE id = ?`, slot, n.ID)
				break
			}
		}
	}
}
