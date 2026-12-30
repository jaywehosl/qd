package store

import (
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/jaywehosl/qd/internal/netstate"
)

//go:embed schema.sql
var schema string

type DB struct {
	sql    *sql.DB
	tx     *sql.Tx
	legacy bool
}

type queries interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

func (d *DB) query() queries {
	if d.tx != nil {
		return d.tx
	}
	return d.sql
}

func (d *DB) transact(run func(*DB) error) error {
	if d.tx != nil {
		return run(d)
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = run(&DB{tx: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) identityColumn() string {
	if d.legacy {
		return "''"
	}
	return "uid"
}

func Open(path string) (*DB, error) {
	h, err := sql.Open("sqlite", path+
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	if _, err := h.Exec(schema); err != nil {
		h.Close()
		return nil, fmt.Errorf("store: applying schema: %w", err)
	}
	for _, add := range []string{
		`ALTER TABLE operations ADD COLUMN kind TEXT NOT NULL DEFAULT 'sync'`,
		`ALTER TABLE operations ADD COLUMN actor_tag TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN device TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN finished_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE operations ADD COLUMN reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE operations ADD COLUMN restarting INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE operations ADD COLUMN details TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE edits ADD COLUMN details TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE clients ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE entrypoints ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE dns_records ADD COLUMN uid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE clients ADD COLUMN admin INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE clients ADD COLUMN device_limit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE devices ADD COLUMN model TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE devices ADD COLUMN kind TEXT NOT NULL DEFAULT 'desktop'`,
		`ALTER TABLE devices ADD COLUMN blocked INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE devices ADD COLUMN version TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN device_limit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE clients ADD COLUMN allow_exit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE network ADD COLUMN refresh_minutes INTEGER NOT NULL DEFAULT 480`,
		`ALTER TABLE nodes ADD COLUMN uuid TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN dns_primary TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN dns_secondary TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE network ADD COLUMN dns_primary TEXT NOT NULL DEFAULT '1.1.1.1'`,
		`ALTER TABLE network ADD COLUMN dns_secondary TEXT NOT NULL DEFAULT '8.8.8.8'`,
		`ALTER TABLE network ADD COLUMN dns_cache INTEGER NOT NULL DEFAULT 4096`,
		`ALTER TABLE network ADD COLUMN dns_min_ttl INTEGER NOT NULL DEFAULT 60`,
		`ALTER TABLE network ADD COLUMN dns_max_ttl INTEGER NOT NULL DEFAULT 3600`,
		`ALTER TABLE network ADD COLUMN dns_stale INTEGER NOT NULL DEFAULT 60`,
		`ALTER TABLE network ADD COLUMN mtu INTEGER NOT NULL DEFAULT 1500`,
		`ALTER TABLE network ADD COLUMN stats_seconds INTEGER NOT NULL DEFAULT 5`,
		`ALTER TABLE network ADD COLUMN pool TEXT NOT NULL DEFAULT '10.7.0.0/16'`,
		`ALTER TABLE network ADD COLUMN brutal_mbit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE network ADD COLUMN bbr_profile TEXT NOT NULL DEFAULT 'standard'`,
		`ALTER TABLE network ADD COLUMN max_streams INTEGER NOT NULL DEFAULT 65536`,
		`ALTER TABLE network ADD COLUMN stream_window INTEGER NOT NULL DEFAULT 512`,
		`ALTER TABLE network ADD COLUMN max_stream_window INTEGER NOT NULL DEFAULT 16384`,
		`ALTER TABLE network ADD COLUMN conn_window INTEGER NOT NULL DEFAULT 98304`,
		`ALTER TABLE network ADD COLUMN max_conn_window INTEGER NOT NULL DEFAULT 98304`,
		`ALTER TABLE network ADD COLUMN idle_seconds INTEGER NOT NULL DEFAULT 90`,
		`ALTER TABLE network ADD COLUMN keepalive_seconds INTEGER NOT NULL DEFAULT 15`,
		`ALTER TABLE network ADD COLUMN socket_buffer INTEGER NOT NULL DEFAULT 2048`,
		`ALTER TABLE nodes ADD COLUMN authority TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN cert_path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN key_path TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE network ADD COLUMN ech_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE nodes ADD COLUMN nat_slot INTEGER NOT NULL DEFAULT -1`,
		`ALTER TABLE nodes ADD COLUMN retired INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE nodes ADD COLUMN retirement_ref TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE network ADD COLUMN client_version TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE network ADD COLUMN client_releases TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE groups ADD COLUMN allow_dev INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE groups ADD COLUMN allow_core INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE network ADD COLUMN block_tier TEXT NOT NULL DEFAULT 'pro'`,
		`ALTER TABLE network ADD COLUMN block_tif INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE dns_records ADD COLUMN allow INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE network ADD COLUMN ipv6 INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE network ADD COLUMN ech_secret TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE exit_log ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE exit_log ADD COLUMN last_up INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE exit_log ADD COLUMN last_down INTEGER NOT NULL DEFAULT 0`,
		`DROP INDEX IF EXISTS idx_revisions_published`,
		`ALTER TABLE revisions DROP COLUMN published_at`,
		`ALTER TABLE revisions DROP COLUMN state_json`,
		`DROP TABLE IF EXISTS node_state`,
		`DROP TABLE IF EXISTS node_metrics`,
	} {
		if _, err := h.Exec(add); err != nil && !strings.Contains(err.Error(), "duplicate column") &&
			!strings.Contains(err.Error(), "no such column") {
			h.Close()
			return nil, fmt.Errorf("store: %s: %w", add, err)
		}
	}
	d := &DB{sql: h}
	if err := d.migrateWindows(); err != nil {
		h.Close()
		return nil, err
	}
	if err := d.assignIDs(); err != nil {
		h.Close()
		return nil, err
	}
	d.settleSlots()
	return d, nil
}

func OpenRead(path string) (*DB, error) {
	h, err := sql.Open("sqlite", path+
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(2000)&mode=ro")
	if err != nil {
		return nil, err
	}
	if err := h.Ping(); err != nil {
		h.Close()
		return nil, err
	}
	var count int
	if err := h.QueryRow("SELECT count(*) FROM pragma_table_info('nodes') WHERE name='uid'").Scan(&count); err != nil {
		h.Close()
		return nil, err
	}
	return &DB{sql: h, legacy: count == 0}, nil
}

func (d *DB) Close() error { return d.sql.Close() }

func (d *DB) SQL() *sql.DB { return d.sql }

func (d *DB) LoadState() (*netstate.State, error) {
	s := &netstate.State{}
	var err error
	if s.Nodes, err = d.Nodes(); err != nil {
		return nil, err
	}
	if s.Entrypoints, err = d.Entrypoints(); err != nil {
		return nil, err
	}
	if s.Groups, err = d.Groups(); err != nil {
		return nil, err
	}
	if s.Clients, err = d.Clients(); err != nil {
		return nil, err
	}
	return s, nil
}

func (d *DB) NetworkKey(now int64) (string, error) {
	var key string
	err := d.sql.QueryRow(`SELECT key FROM network WHERE id = 1`).Scan(&key)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key = hex.EncodeToString(raw)

	if _, err := d.sql.Exec(
		`INSERT INTO network (id, key, created_at) VALUES (1, ?, ?)`, key, now); err != nil {
		return "", err
	}
	return key, nil
}

func (d *DB) SetNetworkKey(key string, now int64) error {
	_, err := d.sql.Exec(
		`INSERT INTO network (id, key, created_at) VALUES (1, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET key = excluded.key`, key, now)
	return err
}

func scan(h queries, query string, fn func(*sql.Rows) error, args ...any) error {
	rows, err := h.Query(query, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", query, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
