package panel

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

func (a *API) deviceID() (string, error) {
	if a.archive == nil {
		return "", fault.Errorf(fault.LocalCopy, "panel storage is unavailable")
	}
	device, err := a.archive.AdminState(a.fleet.scope(), "device")
	if err != nil {
		return "", err
	}
	if len(device) == 0 {
		device = []byte(newUUID())
		if err = a.archive.SaveAdminState(a.fleet.scope(), "device", device); err != nil {
			return "", err
		}
	}
	return string(device), nil
}

func (a *API) prepare(h NodeHealth, op, id string, fields map[string]any, isolated bool) (store.Edit, *store.Snapshot, error) {
	var edit store.Edit
	device, err := a.deviceID()
	if err != nil {
		return edit, nil, err
	}
	a.fleet.mu.RLock()
	local := a.fleet.config
	a.fleet.mu.RUnlock()
	if !isolated {
		if local == nil {
			_, existing, e := a.cachedBackup()
			if e != nil && e != errNoBackup {
				return edit, nil, e
			}
			local = existing
		}
		if local != nil && local.Stamp() != h.stamp() {
			base := local.Stamp()
			if local.Revision >= h.Revision || base.Digest != h.Digest && !a.fleet.verifiedFrom(h.stamp(), base) && !a.fleet.descends(h, base) {
				return edit, nil, fault.Errorf(fault.Diverged, "local and remote configurations diverged, choose a source before editing")
			}
		}
	}
	s := local
	if s == nil || s.Stamp() != h.stamp() {
		_, s, err = a.verifiedBackup(h)
		if err != nil {
			return edit, nil, err
		}
	}
	if op == "network.settings.save" {
		if err = checkSettings(s.Settings, fields); err != nil {
			return edit, nil, err
		}
	}
	if op == "clients.save" {
		if tag, ok := fields["group"].(string); ok {
			delete(fields, "group")
			group := 0
			if tag != "" {
				for _, g := range s.Groups {
					if g.Tag == tag {
						group = g.ID
						break
					}
				}
				if group == 0 {
					return edit, nil, fmt.Errorf("no group %q", tag)
				}
			}
			fields["groupId"] = group
		}
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return edit, nil, err
	}
	edit = store.Edit{ID: id, Device: device, Base: h.stamp(), Action: op, At: time.Now().UnixMilli(), Body: body}
	next, err := s.Prepare(edit, a.fleet.Token())
	if err != nil {
		return edit, nil, err
	}
	edit.Target = next.Stamp()
	edit.RestartFields = store.RestartFields(s.Settings, next.Settings)
	return edit, next, nil
}

func (a *API) configFile(s *store.Snapshot) ([]byte, error) {
	dir, err := os.MkdirTemp(a.archive.StorageDir(), "qd-edit-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "config.db")
	if err = s.Export(path); err != nil {
		return nil, err
	}
	blob, err := os.ReadFile(path)
	if len(blob) > store.MaxBackup {
		return nil, fault.Errorf(fault.Backup, "configuration exceeds the backup limit")
	}
	return blob, err
}

func (a *API) verifiedConfig(target store.Stamp, blob []byte) (*store.Snapshot, error) {
	s, err := a.parseBackup(blob)
	if err != nil {
		return nil, err
	}
	if s.Stamp() != target {
		return nil, fault.Errorf(fault.LocalCopy, "local copy verification failed")
	}
	return s, nil
}

func (a *API) useConfig(s *store.Snapshot) {
	a.fleet.localConfig(s)
	a.saved = s.Stamp()
	a.cache.forget()
}

func (a *API) disableReservedNode(h NodeHealth, id string) error {
	if !h.Online || h.Mismatch {
		return fault.Errorf(fault.Identity, "unavailable or unexpected node identity")
	}
	edit, _, err := a.prepare(h, "nodes.save", id, map[string]any{"id": h.ID, "uid": h.UID, "enable": false}, true)
	if err != nil {
		return err
	}
	edit.RetireUID = h.UID
	data, err := a.fleet.ask(h.NodeAddress, edit.Action, edit)
	var result struct {
		Stamp   store.Stamp
		Retired bool
	}
	if err == nil && json.Unmarshal(data, &result) == nil && result.Stamp == edit.Target {
		if !result.Retired {
			return fault.New(fault.Retired, "node disabled but retirement not confirmed")
		}
		return nil
	}
	if a.fleet.retirementStatus(h.NodeAddress, id) == nil {
		return nil
	}
	if err != nil {
		return err
	}
	return fault.Errorf(fault.Receipt, "invalid reply to node disable request")
}

func (f *Fleet) retirementStatus(n NodeAddress, id string) error {
	raw, err := f.ask(n, "db.editStatus", map[string]any{"id": id, "uid": n.UID, "network": f.network, "retirement": true})
	if err != nil {
		return fault.WithSubject(fault.Fallback(err, fault.NoReply), n.Tag)
	}
	var status struct {
		ID, UID, Network, State string
		Stamp                   store.Stamp
		Retired                 *bool
	}
	denied := fault.WithSubject(fault.New(fault.SSHRemoval, "retirement could not be verified"), n.Tag)
	if json.Unmarshal(raw, &status) != nil || status.ID != id || status.UID != n.UID || status.Network != f.network {
		return denied
	}
	if status.Retired != nil {
		if !*status.Retired {
			return denied
		}
		return nil
	}
	if status.State != store.Confirmed || status.Stamp.Digest == "" {
		return denied
	}
	h := f.inspect(n)
	if !h.Online || h.Mismatch || h.PendingUntil != 0 || h.Network != f.network || h.stamp() != status.Stamp ||
		h.Change == nil || h.Change.Ref != store.OperationRef(id) || h.Change.Action != "nodes.save" {
		return denied
	}
	if _, err := f.ask(n, "whoami", map[string]string{"token": f.Token()}); fault.Of(err) != fault.Retired {
		return denied
	}
	return nil
}
