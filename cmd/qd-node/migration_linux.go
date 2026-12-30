package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/store"
)

func migrationRequested() bool {
	requested := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "migrate-in", "migrate-out", "confirm-migration":
			requested = true
		}
	})
	return requested
}

func migrateNode(path, config, out, in, confirm string, opts initOptions) error {
	if (out == "") == (in == "") || flag.NArg() != 0 {
		return errors.New("choose exactly one of -migrate-in and -migrate-out")
	}
	var conflict string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "config", "db", "migrate-out", "migrate-in", "confirm-migration":
			if f.Value.String() == "" || f.Name == "confirm-migration" && in == "" {
				conflict = f.Name
			}
			return
		case "address", "node-id", "cert", "key-file":
			if in != "" {
				return
			}
		}
		conflict = f.Name
	})
	if conflict != "" {
		return fmt.Errorf("invalid or conflicting -%s for this migration", conflict)
	}
	if strings.ContainsAny(path, "?\r\n") || strings.ContainsAny(out, "?\r\n") {
		return errors.New("invalid database path")
	}
	if out != "" {
		return exportNode(path, config, out)
	}
	if opts.address == "" || opts.nodeID < 0 {
		return errors.New("pass -address with the existing domain and optionally -node-id")
	}
	return importNode(path, config, in, confirm, opts)
}

func requireVacant(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("refusing to overwrite %s", path)
}

func vacantDatabase(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal", ".self"} {
		if err := requireVacant(path + suffix); err != nil {
			return err
		}
	}
	return nil
}

func exportNode(path, config, out string) error {
	if err := vacantDatabase(out); err != nil {
		return err
	}
	cfg, err := readConfig(config)
	if err != nil {
		return err
	}
	db, path, err := cliDatabase(cfg, path, store.OpenRead)
	if err != nil {
		return err
	}
	defer db.Close()
	identity := readSelfUUID(path)
	if cfg.UUID != "" && identity != "" && cfg.UUID != identity {
		return errors.New("node configuration and database .self file identify different nodes")
	}
	if cfg.UUID == "" {
		cfg.UUID = identity
	}
	if cfg.UUID == "" {
		return errors.New("cannot identify this node from its config or .self file")
	}
	dir, err := os.MkdirTemp(filepath.Dir(out), ".qd-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	copyPath := filepath.Join(dir, "move.db")
	if _, err = db.SQL().Exec("VACUUM INTO ?", copyPath); err != nil {
		return fmt.Errorf("copying the running database: %w", err)
	}
	if err = os.Chmod(copyPath, 0600); err != nil {
		return err
	}
	s, err := store.ReadBackup(copyPath)
	if err != nil {
		return err
	}
	var self *netstate.Node
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.UUID == cfg.UUID && (cfg.ID == 0 || cfg.ID == n.ID) {
			self = n
			break
		}
	}
	if self == nil || self.UID == cfg.BootstrapUID {
		return errors.New("node identity is missing or still awaiting initial synchronization")
	}
	if err = checkMove(s, self); err != nil {
		return err
	}
	if err = stageExport(copyPath, self.UID); err != nil {
		return err
	}
	verified, err := store.ReadBackup(copyPath)
	if err != nil {
		return err
	}
	if verified.Stamp() != s.Stamp() {
		return errors.New("export changed the network configuration")
	}
	sum := sumOf(copyPath)
	if sum == "" {
		return errors.New("cannot read the exported database")
	}
	if err = os.Link(copyPath, out); err != nil {
		return err
	}
	fmt.Printf("node-id=%d\naddress=%s\nrevision=%d\nsha256=%s\n", self.ID, self.Address, s.Revision, sum)
	return nil
}

func stageExport(path, uid string) error {
	db, err := store.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = settledDatabase(db); err != nil {
		return err
	}
	if _, err = db.SQL().Exec("CREATE TABLE qd_migration(node_uid TEXT NOT NULL)"); err != nil {
		return err
	}
	if _, err = db.SQL().Exec("INSERT INTO qd_migration VALUES (?)", uid); err != nil {
		return err
	}
	return checkpointMove(db)
}

func checkpointMove(db *store.DB) error {
	var busy, frames, written int
	if err := db.SQL().QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &written); err != nil {
		return err
	}
	if busy != 0 || frames != written {
		return errors.New("cannot consolidate the migration database")
	}
	return nil
}

func settledDatabase(db *store.DB) error {
	pending, err := db.Pending()
	if err != nil {
		return err
	}
	if pending != nil {
		return errors.New("resolve the pending restore before migrating")
	}
	return nil
}

func checkMove(s *store.Snapshot, self *netstate.Node) error {
	if key, err := hex.DecodeString(s.Key); err != nil || len(key) != qdcrypt.KeySize {
		return errors.New("invalid network key")
	}
	if s.Revision == 0 && len(s.Nodes) == 1 && len(s.Groups) == 0 && len(s.Clients) == 1 && s.Clients[0].GroupID == 0 {
		return errors.New("a new node awaiting its first sync cannot supply the network")
	}
	if err := checkTag("node tag", self.Tag, false); err != nil {
		return err
	}
	if strings.ContainsFunc(self.Address+self.TLSAuthority()+self.UUID, unicode.IsControl) {
		return errors.New("invalid node address, authority or identity")
	}
	for _, n := range s.Nodes {
		if n.ID != self.ID && n.UUID == self.UUID {
			return errors.New("several nodes have the same identity")
		}
	}
	hasEntry := false
	for _, e := range s.Entrypoints {
		if e.NodeID == self.ID {
			hasEntry = true
			break
		}
	}
	if !hasEntry {
		return errors.New("missing entrypoint for this node")
	}
	for _, c := range s.Clients {
		if c.Admin && c.Enable && (c.ExpiryAt == 0 || c.ExpiryAt > time.Now().UnixMilli()) {
			return s.Check(s.Key, c.UUID)
		}
	}
	return errors.New("no active administrator in this database")
}

func copyMoveFile(src, dst string) (string, error) {
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(src + suffix); err == nil {
			if info.Size() > 0 {
				return "", errors.New("use -migrate-out to capture a running database")
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 512 || info.Size() > store.MaxBackup {
		return "", errors.New("expected a standalone SQLite copy up to 256 MiB")
	}
	r, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer r.Close()
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r, info.Size()+1))
	closeErr := w.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n != info.Size() {
		return "", errors.New("migration file changed while reading")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func importNode(path, config, in, confirm string, opts initOptions) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err = vacantDatabase(path); err != nil {
		return err
	}
	if err = requireVacant(config); err != nil {
		return err
	}
	base := ""
	if confirm != "" {
		base = filepath.Dir(path)
		if err = os.MkdirAll(base, 0700); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp(base, ".qd-move-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "source.db")
	sum, err := copyMoveFile(in, src)
	if err != nil {
		return err
	}
	s, err := store.ReadBackup(src)
	if err != nil {
		return err
	}
	var self *netstate.Node
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if !strings.EqualFold(n.Address, opts.address) || opts.nodeID != 0 && n.ID != opts.nodeID {
			continue
		}
		if self != nil {
			return errors.New("several nodes use this address, specify -node-id")
		}
		self = n
	}
	if self == nil {
		return errors.New("no node matches the requested domain and ID")
	}
	if err = checkMove(s, self); err != nil {
		return err
	}
	token := fmt.Sprintf("%x", sha256.Sum256([]byte(sum+" "+self.UID)))
	if confirm != "" {
		if token != confirm {
			return errors.New("file or node changed, repeat the preview")
		}
		if err = checkMoveTLS(self, opts.certPath, opts.keyPath); err != nil {
			return err
		}
		if self.CertPath, err = filepath.Abs(opts.certPath); err != nil {
			return err
		}
		if self.KeyPath, err = filepath.Abs(opts.keyPath); err != nil {
			return err
		}
	}
	full, err := prepareMove(src, self, confirm != "")
	if err != nil {
		return err
	}
	kind := "configuration"
	if full {
		kind = "full"
	}
	fmt.Printf("source=%s\nnetwork=%s\nnode-id=%d\naddress=%s\nport=%d\nauthority=%s\nrole=%s\nenabled=%t\nrevision=%d\nnodes=%d\nclients=%d\nsha256=%s\n",
		kind, s.NetworkID(), self.ID, self.Address, self.Port, self.TLSAuthority(), self.Role, self.Enable, s.Revision, len(s.Nodes), len(s.Clients), sum)
	if confirm == "" {
		fmt.Printf("confirm-migration=%s\n", token)
		return nil
	}
	if !full {
		src = filepath.Join(dir, "config.db")
		if err = s.Export(src); err != nil {
			return err
		}
	}
	check, err := store.ReadBackup(src)
	if err != nil {
		return err
	}
	if check.Stamp() != s.Stamp() {
		return errors.New("migration changed the network configuration")
	}
	if n := check.Node(self.ID); n == nil || n.CertPath != self.CertPath || n.KeyPath != self.KeyPath {
		return errors.New("migration could not save the destination certificate paths")
	}
	cfg := nodeConfig{
		DB: path, ID: self.ID, Tag: self.Tag, UUID: self.UUID, Role: string(self.Role),
		Address: self.Address, Port: self.Port, Authority: self.TLSAuthority(),
		Cert: self.CertPath, Key: self.KeyPath, NAT: qsrv.NATSlot(self.NATSlot).String(),
	}
	if err = installMove(src, config, cfg); err != nil {
		return err
	}
	fmt.Println("migration=installed")
	return nil
}

func prepareMove(path string, self *netstate.Node, install bool) (bool, error) {
	db, err := store.Open(path)
	if err != nil {
		return false, err
	}
	defer db.Close()
	if err = settledDatabase(db); err != nil {
		return false, err
	}
	var full bool
	if err = db.SQL().QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='qd_migration')").Scan(&full); err != nil {
		return false, err
	}
	if full {
		var uid string
		if err = db.SQL().QueryRow("SELECT node_uid FROM qd_migration").Scan(&uid); err != nil {
			return false, err
		}
		if uid != self.UID {
			return false, errors.New("the node export belongs to a different member of the network")
		}
		if !install {
			return true, nil
		}
		if _, err = db.SQL().Exec("UPDATE nodes SET cert_path=?, key_path=? WHERE uid=?", self.CertPath, self.KeyPath, self.UID); err != nil {
			return false, err
		}
		if _, err = db.SQL().Exec("DROP TABLE qd_migration"); err != nil {
			return false, err
		}
		return true, checkpointMove(db)
	}
	return false, nil
}

func checkMoveTLS(self *netstate.Node, cert, key string) error {
	if cert == "" || key == "" {
		return errors.New("pass -cert and -key-file for the existing domain on this server")
	}
	host, _, err := net.SplitHostPort(self.TLSAuthority())
	if err != nil {
		return err
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return errors.New("the destination TLS certificate is outside its validity period")
	}
	return leaf.VerifyHostname(host)
}

func installMove(src, config string, cfg nodeConfig) error {
	parent := filepath.Dir(config)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(parent, ".qd-config-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	conf := filepath.Join(dir, "node.conf")
	if err = writeConfig(conf, cfg); err != nil {
		return err
	}
	if got, err := readConfig(conf); err != nil || got != cfg {
		return errors.New("cannot represent this node in the destination configuration")
	}
	if err = writeSelfUUID(src, cfg.UUID); err != nil {
		return err
	}
	if err = vacantDatabase(cfg.DB); err != nil {
		return err
	}
	for _, file := range [][2]string{{src, cfg.DB}, {selfUUIDPath(src), selfUUIDPath(cfg.DB)}, {conf, config}} {
		if err = os.Link(file[0], file[1]); err != nil {
			return err
		}
		defer func() {
			if err != nil {
				a, e1 := os.Stat(file[0])
				b, e2 := os.Lstat(file[1])
				if e1 == nil && e2 == nil && os.SameFile(a, b) {
					os.Remove(file[1])
				}
			}
		}()
	}
	return nil
}
