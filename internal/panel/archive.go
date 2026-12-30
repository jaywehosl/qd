package panel

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

type adminArchive interface {
	StorageDir() string
	AdminState(scope, name string) ([]byte, error)
	AdminRestores(scope string) ([][]byte, error)
	SaveAdminState(scope, name string, data []byte) error
	SaveAdminBatch(scope string, values map[string][]byte) error
}

func (f *Fleet) scope() string { return sumOf([]byte(hex.EncodeToString(f.key[:]) + ":" + f.Token())) }

type restoreOutcome struct {
	Ref   string
	State string
}

func (f *Fleet) restoreOutcomes() map[string]restoreOutcome {
	if f.outcomes == nil && f.archive != nil {
		raw, err := f.archive.AdminState(f.scope(), "restore.outcomes")
		if err == nil && len(raw) > 0 {
			err = json.Unmarshal(raw, &f.outcomes)
		}
		if err != nil {
			f.outcomes = nil
			fmt.Printf("fleet    reading restore outcomes: %v\n", err)
		}
	}
	return f.outcomes
}

func (f *Fleet) rememberOutcomes(next map[string]restoreOutcome) {
	if f.archive != nil && (f.outcomesDirty || !maps.Equal(next, f.outcomes)) {
		raw, err := json.Marshal(next)
		if err == nil {
			err = f.archive.SaveAdminState(f.scope(), "restore.outcomes", raw)
		}
		f.outcomesDirty = err != nil
		if err != nil {
			fmt.Printf("fleet    saving restore outcomes: %v\n", err)
		}
	}
	f.outcomes = next
}

func (f *Fleet) rememberNodes() {
	if f.archive == nil {
		return
	}
	data, err := json.Marshal(f.Nodes())
	if err == nil {
		err = f.archive.SaveAdminState(f.scope(), "nodes", data)
	}
	if err != nil {
		fmt.Printf("fleet    saving nodes: %v\n", err)
	}
}

type excludedSite struct {
	UID      string `json:"uid"`
	Tag      string `json:"tag"`
	Address  string `json:"address"`
	Revision int    `json:"revision"`
}

func (f *Fleet) recordExclusions(scope string, rows []NodeAddress, removed []excludedSite) error {
	raw, err := f.archive.AdminState(scope, "nodes.excluded")
	if err != nil {
		return err
	}
	var previous []excludedSite
	if len(raw) > 0 {
		if err = json.Unmarshal(raw, &previous); err != nil {
			return err
		}
	}
	known := make(map[string]bool, len(previous))
	for _, n := range previous {
		known[n.UID] = true
	}
	for _, n := range removed {
		if !known[n.UID] {
			previous = append(previous, n)
		}
	}
	notice, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	nodes, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return f.archive.SaveAdminBatch(scope, map[string][]byte{"nodes": nodes, "nodes.excluded": notice})
}

func (f *Fleet) savedNodes() []NodeAddress {
	if f.archive == nil {
		return nil
	}
	data, err := f.archive.AdminState(f.scope(), "nodes")
	var rows []NodeAddress
	if err != nil || len(data) == 0 || json.Unmarshal(data, &rows) != nil {
		return nil
	}
	return rows
}

func (f *Fleet) localConfig(s *store.Snapshot) {
	f.probes.Lock()
	defer f.probes.Unlock()
	stamp := s.Stamp()
	f.mu.Lock()
	f.config, f.localStamp = s, stamp
	f.verified = store.Stamp{}
	f.mu.Unlock()
	raw, err := json.Marshal(s.Rows("nodes.list", stamp))
	var nodes []NodeAddress
	if err == nil && json.Unmarshal(raw, &nodes) == nil {
		f.merge(nodes)
	}
}

func (a *API) parseBackup(blob []byte) (*store.Snapshot, error) {
	if len(blob) < 512 || len(blob) > store.MaxBackup || string(blob[:16]) != "SQLite format 3\x00" {
		return nil, fault.Errorf(fault.Backup, "expected a SQLite backup up to 256 MiB")
	}
	base := ""
	if a.archive != nil {
		base = a.archive.StorageDir()
	}
	dir, err := os.MkdirTemp(base, "qd-verify-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "copy.db")
	if err = os.WriteFile(path, blob, 0600); err != nil {
		return nil, err
	}
	snap, err := store.ReadBackup(path)
	if err != nil {
		return nil, fault.Fallback(err, fault.Backup)
	}
	if err = snap.Check(hex.EncodeToString(a.fleet.key[:]), a.fleet.Token()); err != nil {
		return nil, err
	}
	return snap, nil
}

var errNoBackup = fault.New(fault.LocalCopy, "no local configuration yet")

func (a *API) cachedBackup() ([]byte, *store.Snapshot, error) {
	if a.archive == nil {
		return nil, nil, fault.Errorf(fault.LocalCopy, "admin storage unavailable")
	}
	blob, err := a.archive.AdminState(a.fleet.scope(), "config")
	if err != nil {
		return nil, nil, err
	}
	if len(blob) == 0 {
		return nil, nil, errNoBackup
	}
	s, err := a.parseBackup(blob)
	if err == nil && unjoined(s.Revision, s.State) {
		return nil, nil, errNoBackup
	}
	return blob, s, err
}

func (a *API) verifiedBackup(h NodeHealth) ([]byte, *store.Snapshot, error) {
	if blob, s, err := a.cachedBackup(); err == nil && s.Stamp() == h.stamp() {
		return blob, s, nil
	}
	blob, err := a.pullDB(h.ID)
	if err != nil {
		return nil, nil, err
	}
	s, err := a.parseBackup(blob)
	if err != nil {
		return nil, nil, err
	}
	if s.Stamp() != h.stamp() {
		return nil, nil, fault.WithSubject(fault.Errorf(fault.Changed, "%s changed during export", h.Tag), h.Tag)
	}
	return blob, s, nil
}
