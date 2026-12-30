package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
)

const MaxBackup = 256 << 20

type Stamp struct {
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
}

type Block struct {
	Client      int
	Fingerprint string
}

type Snapshot struct {
	netstate.State
	Key      string
	Settings NetworkSettings
	Records  []DNSRecord
	Blocked  []Block
	Revision int
}

func (d *DB) Snapshot() (*Snapshot, error) {
	if d.tx != nil {
		return d.readSnapshot()
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return (&DB{tx: tx, legacy: d.legacy}).readSnapshot()
}

func (d *DB) readSnapshot() (*Snapshot, error) {
	state, err := d.LoadState()
	if err != nil {
		return nil, err
	}
	s := &Snapshot{State: *state}
	if err = d.query().QueryRow("SELECT key FROM network WHERE id=1").Scan(&s.Key); err != nil {
		return nil, err
	}
	if s.Settings, err = d.NetworkSettings(); err != nil {
		return nil, err
	}
	if s.Records, err = d.DNSRecords(); err != nil {
		return nil, err
	}
	if s.Revision, err = d.Version(); err != nil {
		return nil, err
	}
	err = scan(d.query(), `SELECT client_id,fingerprint FROM devices JOIN clients ON clients.id=devices.client_id WHERE blocked=1 ORDER BY client_id,fingerprint`, func(r *sql.Rows) error {
		var b Block
		if e := r.Scan(&b.Client, &b.Fingerprint); e != nil {
			return e
		}
		s.Blocked = append(s.Blocked, b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if d.legacy {
		for i, t := range s.Nodes {
			s.Nodes[i].UID = legacyID(s.Key, "nodes", t.ID, t.UUID)
		}
		for i, t := range s.Entrypoints {
			s.Entrypoints[i].UID = legacyID(s.Key, "entrypoints", t.ID, "")
		}
		for i, t := range s.Groups {
			s.Groups[i].UID = legacyID(s.Key, "groups", t.ID, "")
		}
		for i, t := range s.Clients {
			s.Clients[i].UID = legacyID(s.Key, "clients", t.ID, t.UUID)
		}
		for i, t := range s.Records {
			s.Records[i].UID = legacyID(s.Key, "dns_records", t.ID, "")
		}
	}
	return s, nil
}

func (s *Snapshot) Stamp() Stamp {
	h := sha256.New()
	enc := json.NewEncoder(h)
	enc.Encode(s.Key)
	enc.Encode(s.Settings)
	for _, n := range s.Nodes {
		enc.Encode(n.Shared())
	}
	enc.Encode(s.Entrypoints)
	enc.Encode(s.Groups)
	for _, c := range s.Clients {
		c.CreatedAt = 0
		enc.Encode(c)
	}
	enc.Encode(s.Records)
	enc.Encode(s.Blocked)
	return Stamp{Revision: s.Revision, Digest: hex.EncodeToString(h.Sum(nil))}
}

func (s *Snapshot) NetworkID() string { return legacyID(s.Key, "network", 1, "") }

func (s *Snapshot) SameNodes(other *Snapshot) error {
	if s.Key != other.Key || len(s.Nodes) != len(other.Nodes) {
		return fault.New(fault.OtherNetwork, "backup belongs to another network or has a different set of nodes")
	}
	for _, n := range s.Nodes {
		v := other.Node(n.ID)
		if v == nil || v.UID != n.UID || v.UUID != n.UUID || !strings.EqualFold(v.Address, n.Address) || v.Port != n.Port || v.Role != n.Role || v.NATSlot != n.NATSlot || v.TLSAuthority() != n.TLSAuthority() {
			return fault.WithSubject(fault.Errorf(fault.OtherNetwork, "backup does not match %s (%s)", n.Tag, n.Address), n.Tag)
		}
	}
	return nil
}

func (s *Snapshot) Admin(key string) string {
	for _, c := range s.Clients {
		if key != "" && c.Admin && c.Enable && c.UUID == key && (c.ExpiryAt == 0 || c.ExpiryAt > time.Now().UnixMilli()) {
			return c.UID
		}
	}
	return ""
}

func (s *Snapshot) Check(key, admin string) error {
	if s.Key == "" || s.Key != key {
		return fault.New(fault.OtherNetwork, "backup belongs to a different network")
	}
	if s.Admin(admin) == "" {
		return fault.New(fault.OwnAccess, "backup does not grant access to this administrator")
	}
	if s.Revision < 0 || len(s.Nodes) == 0 {
		return fault.New(fault.Backup, "missing network configuration")
	}
	if _, err := netip.ParsePrefix(s.Settings.Pool); err != nil {
		return fault.New(fault.Backup, "invalid network pool")
	}
	used := map[string]bool{}
	valid := func(id int, uid string) bool {
		v, err := uuid.Parse(uid)
		if id <= 0 || err != nil || v == uuid.Nil || v.String() != uid || used[uid] {
			return false
		}
		used[uid] = true
		return true
	}
	entries := map[int]bool{}
	slots := map[int]bool{}
	for _, n := range s.Nodes {
		if !valid(n.ID, n.UID) || n.Address == "" || n.Port < 1 || n.Port > 65535 || n.UUID == "" ||
			(n.Role != netstate.RoleIngress && n.Role != netstate.RoleEgress) || n.NATSlot < 0 || n.NATSlot >= netstate.NATSlots || slots[n.NATSlot] {
			return fault.Errorf(fault.Backup, "invalid node %d in backup", n.ID)
		}
		slots[n.NATSlot] = true
	}
	for _, e := range s.Entrypoints {
		n := s.Node(e.NodeID)
		if !valid(e.ID, e.UID) || n == nil || e.Port < 1 || e.Port > 65535 {
			return fault.Errorf(fault.Backup, "invalid entrypoint %d", e.ID)
		}
		entries[e.ID] = n.Role == netstate.RoleIngress
	}
	for _, g := range s.Groups {
		if !valid(g.ID, g.UID) {
			return fault.Errorf(fault.Backup, "invalid group %d", g.ID)
		}
		for _, id := range g.EntrypointIDs {
			if !entries[id] {
				return fault.Errorf(fault.Backup, "invalid entrypoint %d in group %d", id, g.ID)
			}
		}
	}
	for _, c := range s.Clients {
		if !valid(c.ID, c.UID) || c.UUID == "" || (c.GroupID != 0 && s.Group(c.GroupID) == nil) {
			return fault.Errorf(fault.Backup, "invalid client %d", c.ID)
		}
	}
	for _, r := range s.Records {
		if !valid(r.ID, r.UID) || strings.TrimSpace(r.Suffix) == "" {
			return fault.Errorf(fault.Backup, "invalid DNS record %d", r.ID)
		}
	}
	return nil
}

func ReadBackup(path string) (*Snapshot, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() < 512 || info.Size() > MaxBackup {
		return nil, fault.New(fault.Backup, "invalid backup size")
	}
	db, err := OpenRead(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.sql.SetMaxOpenConns(1)
	if _, err = db.sql.Exec("PRAGMA trusted_schema=OFF; PRAGMA query_only=ON"); err != nil {
		return nil, err
	}
	var result string
	if err = db.sql.QueryRow("PRAGMA quick_check(1)").Scan(&result); err != nil || result != "ok" {
		return nil, fault.New(fault.Backup, "damaged SQLite backup")
	}
	if err = db.sql.QueryRow("PRAGMA foreign_key_check").Scan(new(string), new(any), new(string), new(int)); !errors.Is(err, sql.ErrNoRows) {
		return nil, fault.New(fault.Backup, "broken references in backup")
	}
	return db.Snapshot()
}

func (s *Snapshot) Export(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	db, err := Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.write(tx, s.Revision); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	_, err = db.sql.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}
