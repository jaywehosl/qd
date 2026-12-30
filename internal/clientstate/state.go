package clientstate

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

type DB struct {
	sql     *sql.DB
	dir     string
	usageMu sync.Mutex
	usage   usageBatch
}

func (d *DB) StorageDir() string { return d.dir }

func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}

	handle, err := sql.Open("sqlite", path+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}

	handle.SetMaxOpenConns(1)

	if _, err := handle.Exec(schema); err != nil {
		handle.Close()
		return nil, fmt.Errorf("clientstate: schema: %w", err)
	}
	for _, drop := range []string{
		`ALTER TABLE subscription ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE subscription ADD COLUMN refresh_nodes TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE subscription ADD COLUMN admin_denied INTEGER NOT NULL DEFAULT -1`,
		`ALTER TABLE rules DROP COLUMN matched`,
		`ALTER TABLE domain_rules DROP COLUMN matched`,
		`ALTER TABLE samples DROP COLUMN reorder`,
		`ALTER TABLE samples DROP COLUMN retries`,
		`ALTER TABLE samples DROP COLUMN lost`,
		`ALTER TABLE samples DROP COLUMN drops`,
		`ALTER TABLE samples DROP COLUMN send_drop`,
		`ALTER TABLE samples DROP COLUMN send_err`,
		`DELETE FROM settings WHERE key = 'ratePinned'`,
		`INSERT OR IGNORE INTO relays (link, enabled, created)
		 SELECT value, 1, CAST(strftime('%s', 'now') AS INTEGER) * 1000 FROM settings WHERE key = 'relay' AND value != ''`,
		`DELETE FROM settings WHERE key = 'relay'`,
		`DROP TABLE IF EXISTS sites`,
	} {
		handle.Exec(drop)
	}
	return &DB{sql: handle, dir: filepath.Dir(path)}, nil
}

func (d *DB) Close() error {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	d.usage.generation++
	return errors.Join(d.flushUsage(), d.sql.Close())
}

type Subscription struct {
	URI          string
	Key          string
	Label        string
	Tag          string
	Admin        bool
	AdminDenied  int
	AllowExit    bool
	ExpiresAt    int64
	CreatedAt    int64
	LastRefresh  int64
	Revision     int
	RefreshNodes string
	Imported     bool
}

func (d *DB) Subscription() (Subscription, error) {
	var s Subscription
	err := d.sql.QueryRow(
		`SELECT uri, key, label, tag, admin, allow_exit, expires_at, created_at, last_refresh, revision, refresh_nodes, admin_denied
		   FROM subscription WHERE id = 1`,
	).Scan(&s.URI, &s.Key, &s.Label, &s.Tag, &s.Admin, &s.AllowExit, &s.ExpiresAt, &s.CreatedAt, &s.LastRefresh, &s.Revision, &s.RefreshNodes, &s.AdminDenied)
	if errors.Is(err, sql.ErrNoRows) {
		return Subscription{}, nil
	}
	if err != nil {
		return Subscription{}, err
	}
	s.Imported = s.Key != ""
	return s, nil
}

const saveSubscription = `
		INSERT INTO subscription (id, uri, key, label, tag, admin, allow_exit, expires_at, created_at, last_refresh, revision, refresh_nodes)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			admin_denied = CASE WHEN key=excluded.key AND created_at=excluded.created_at THEN admin_denied ELSE -1 END,
			uri = excluded.uri, key = excluded.key, label = excluded.label,
			tag = excluded.tag, admin = excluded.admin, allow_exit = excluded.allow_exit,
			expires_at = excluded.expires_at, created_at = excluded.created_at,
			last_refresh = excluded.last_refresh, revision = excluded.revision, refresh_nodes = excluded.refresh_nodes`

func (s Subscription) values() []any {
	return []any{s.URI, s.Key, s.Label, s.Tag, s.Admin, s.AllowExit, s.ExpiresAt, s.CreatedAt, s.LastRefresh, s.Revision, s.RefreshNodes}
}

func (d *DB) SaveSubscription(s Subscription) error {
	_, err := d.sql.Exec(saveSubscription, s.values()...)
	return err
}

func (d *DB) mark(column string, value any) error {
	_, err := d.sql.Exec("UPDATE subscription SET "+column+" = ? WHERE id = 1", value)
	return err
}

func (d *DB) SetAdmin(sub Subscription, on bool) error {
	return d.SetAdminAt(sub, sub.Revision, on)
}

func (d *DB) SetAdminAt(sub Subscription, revision int, on bool) error {
	if on {
		_, err := d.sql.Exec(`UPDATE subscription SET admin=1 WHERE id=1 AND key=? AND created_at=?
			AND revision<=? AND admin_denied<? AND admin=0`, sub.Key, sub.CreatedAt, revision, revision)
		return err
	}
	_, err := d.sql.Exec(`UPDATE subscription SET admin=0,admin_denied=MAX(admin_denied,?)
		WHERE id=1 AND key=? AND created_at=? AND revision<=? AND (admin<>0 OR admin_denied<?)`,
		revision, sub.Key, sub.CreatedAt, revision, revision)
	return err
}

func (d *DB) SetAllowExit(on bool) error { return d.mark("allow_exit", on) }

func (d *DB) SetLastRefresh(ms int64) error { return d.mark("last_refresh", ms) }

func (d *DB) ClearSubscription() error {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM subscription`,
		`DELETE FROM admin_state`,
		`DELETE FROM nodes`,
		`DELETE FROM ech`,
		`DELETE FROM tickets`,
		`DELETE FROM tokens`,
		`DELETE FROM notifications`,
		`DELETE FROM samples`,
		`DELETE FROM traffic`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	d.usage = usageBatch{generation: d.usage.generation + 1}
	return nil
}

type Node struct {
	ID        int
	Name      string
	Role      string
	Address   string
	Port      int
	LatencyMs int
	Reachable bool
	Selected  bool
}

func (n Node) Endpoint() string { return net.JoinHostPort(n.Address, strconv.Itoa(n.Port)) }

func (d *DB) Nodes() ([]Node, error) {
	rows, err := d.sql.Query(
		`SELECT id, name, role, address, port, latency_ms, reachable, selected FROM nodes ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Node{}
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.Name, &n.Role, &n.Address, &n.Port,
			&n.LatencyMs, &n.Reachable, &n.Selected); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (d *DB) ReplaceNodes(nodes []Node) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceNodes(tx, nodes); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) SubscriptionNodes(sub Subscription) ([]Node, error) {
	if sub.RefreshNodes == "" {
		return d.Nodes()
	}
	var addresses []string
	if err := json.Unmarshal([]byte(sub.RefreshNodes), &addresses); err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(addresses))
	for i, addr := range addresses {
		e, err := parseEndpoint(addr)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, Node{ID: i + 1, Address: e.Address, Port: e.Port, Role: "refresh"})
	}
	return nodes, nil
}

func (d *DB) SaveRoutes(sub Subscription, revision int, active, contacts []Node) error {
	refresh := ""
	if len(active) == 0 {
		addresses := make([]string, 0, len(contacts))
		for _, n := range contacts {
			addresses = append(addresses, n.Endpoint())
		}
		raw, err := json.Marshal(addresses)
		if err != nil {
			return err
		}
		refresh = string(raw)
		if refresh == sub.RefreshNodes && revision == sub.Revision {
			return nil
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE subscription SET revision=?, refresh_nodes=?
		WHERE id=1 AND key=? AND created_at=? AND revision=? AND refresh_nodes=?`,
		revision, refresh, sub.Key, sub.CreatedAt, sub.Revision, sub.RefreshNodes)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return errors.New("subscription changed while updating routes")
	}
	if err = replaceNodes(tx, active); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceNodes(tx *sql.Tx, nodes []Node) error {
	if _, err := tx.Exec(`DELETE FROM nodes`); err != nil {
		return err
	}
	for _, n := range nodes {
		if _, err := tx.Exec(
			`INSERT INTO nodes (id, name, role, address, port, latency_ms, reachable, selected)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			n.ID, n.Name, n.Role, n.Address, n.Port, n.LatencyMs, n.Reachable, n.Selected); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) MarkNode(id, latencyMs int, reachable, selected bool) error {
	_, err := d.sql.Exec(
		`UPDATE nodes SET latency_ms = ?, reachable = ?, selected = ? WHERE id = ?`,
		latencyMs, reachable, selected, id)
	return err
}

func (d *DB) MarkReach(n Node, latencyMs int, reachable bool) error {
	_, err := d.sql.Exec(
		`UPDATE nodes SET latency_ms = ?, reachable = ? WHERE id = ? AND address = ? AND port = ?`,
		latencyMs, reachable, n.ID, n.Address, n.Port)
	return err
}

func (d *DB) ClearSelection() error {
	_, err := d.sql.Exec(`UPDATE nodes SET selected = 0`)
	return err
}

type Settings struct {
	RefreshMinutes     int    `json:"refreshMinutes"`
	RefreshPinned      bool   `json:"refreshPinned"`
	Autostart          bool   `json:"autostart"`
	AutostartBehaviour string `json:"autostartBehaviour"`
	ManualBehaviour    string `json:"manualBehaviour"`

	NetworkKey string `json:"-"`

	Egress  bool `json:"-"`
	Adblock bool `json:"-"`

	FixedRate  int    `json:"fixedRate"`
	BBRProfile string `json:"-"`

	RelayMode string `json:"relayMode"`
}

const (
	RelayOff  = "off"
	RelayAuto = "auto"
	RelayOnly = "only"
)

func defaultSettings() Settings {
	return Settings{
		RefreshMinutes:     60,
		AutostartBehaviour: "tray",
		ManualBehaviour:    "open",
		RelayMode:          RelayAuto,
	}
}

func (d *DB) Settings() (Settings, error) {
	s := defaultSettings()

	rows, err := d.sql.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return s, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return s, err
		}
		switch k {
		case "refreshMinutes":
			s.RefreshMinutes = atoiOr(v, s.RefreshMinutes)
		case "refreshPinned":
			s.RefreshPinned = v == "1"
		case "autostart":
			s.Autostart = v == "1"
		case "autostartBehaviour":
			s.AutostartBehaviour = v
		case "manualBehaviour":
			s.ManualBehaviour = v
		case "networkKey":
			s.NetworkKey = v
		case "egress":
			s.Egress = v == "1"
		case "adblock":
			s.Adblock = v == "1"
		case "fixedRate":
			s.FixedRate = atoiOr(v, 0)
		case "bbrProfile":
			s.BBRProfile = v
		case "relayMode":
			s.RelayMode = v
		}
	}
	return s, rows.Err()
}

func (d *DB) SaveSettings(s Settings) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for k, v := range map[string]string{
		"refreshMinutes":     strconv.Itoa(s.RefreshMinutes),
		"refreshPinned":      boolText(s.RefreshPinned),
		"autostart":          boolText(s.Autostart),
		"autostartBehaviour": s.AutostartBehaviour,
		"manualBehaviour":    s.ManualBehaviour,
		"networkKey":         s.NetworkKey,
		"egress":             boolText(s.Egress),
		"adblock":            boolText(s.Adblock),
		"fixedRate":          strconv.Itoa(s.FixedRate),
		"bbrProfile":         s.BBRProfile,
		"relayMode":          s.RelayMode,
	} {
		if _, err := tx.Exec(
			`INSERT INTO settings (key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) Value(key string) (string, error) {
	var value string
	err := d.sql.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (d *DB) AdminState(scope, name string) ([]byte, error) {
	var raw []byte
	err := d.sql.QueryRow("SELECT data FROM admin_state WHERE scope=? AND name=?", scope, name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}

func (d *DB) SavedSSH(scope string) ([]string, error) {
	rows, err := d.sql.Query("SELECT substr(name,12) FROM admin_state WHERE scope=? AND name GLOB 'ssh.secret/*' ORDER BY name", scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var addr string
		if err := rows.Scan(&addr); err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, rows.Err()
}

func (d *DB) SaveAdminState(scope, name string, raw []byte) error {
	_, err := d.sql.Exec(saveAdmin, scope, name, raw)
	return err
}

func (d *DB) AdminRestores(scope string) ([][]byte, error) {
	rows, err := d.sql.Query(`SELECT data FROM admin_state WHERE scope=? AND (name='restore' OR name GLOB 'restore/*')
		ORDER BY (name='restore') DESC, rowid DESC LIMIT 30`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		results = append(results, raw)
	}
	return results, rows.Err()
}

const saveAdmin = "INSERT INTO admin_state(scope,name,data) VALUES(?,?,?) ON CONFLICT(scope,name) DO UPDATE SET data=excluded.data WHERE data<>excluded.data"

type AdminSession struct {
	*DB
	sub Subscription
}

func (d *DB) AdminSession(sub Subscription) *AdminSession {
	return &AdminSession{DB: d, sub: sub}
}

func (s *AdminSession) SaveAdminState(scope, name string, raw []byte) error {
	return s.SaveAdminBatch(scope, map[string][]byte{name: raw})
}

func (s *AdminSession) SaveAdminBatch(scope string, values map[string][]byte) error {
	return s.saveAdminBatch(scope, values, &s.sub)
}

func (d *DB) SaveAdminBatch(scope string, values map[string][]byte) error {
	return d.saveAdminBatch(scope, values, nil)
}

func (d *DB) saveAdminBatch(scope string, values map[string][]byte, sub *Subscription) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if sub != nil {
		var current bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM subscription WHERE id=1 AND key=? AND created_at=?)", sub.Key, sub.CreatedAt).Scan(&current); err != nil {
			return err
		}
		if !current {
			return errors.New("admin subscription has changed")
		}
	}
	for name, raw := range values {
		if raw == nil {
			_, err = tx.Exec("DELETE FROM admin_state WHERE scope=? AND name=?", scope, name)
		} else {
			_, err = tx.Exec(saveAdmin, scope, name, raw)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) SetValue(key, value string) error {
	_, err := d.sql.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (d *DB) ResetSettings() error {
	for _, table := range []string{"settings", "rules", "domain_rules", "bundle_rules", "relays"} {
		if _, err := d.sql.Exec(`DELETE FROM ` + table); err != nil {
			return err
		}
	}
	return nil
}

func atoiOr(s string, fallback int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return fallback
	}
	return n
}

func boolText(v bool) string {
	if v {
		return "1"
	}
	return "0"
}
