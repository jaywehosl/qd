package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jaywehosl/qd/internal/store"
)

type editNode struct {
	ID              int
	UID, Tag, State string
	NewAddress      string `json:"newAddress,omitempty"`
	NewPort         int    `json:"newPort,omitempty"`
}

type editReceipt struct {
	ID, Device, Actor, Action string
	At                        int64
	Local, Target             store.Stamp
	Draft, Unread, Reported   bool
	Removed                   *editNode `json:"removed,omitempty"`
	Cleaned                   bool      `json:"cleaned,omitempty"`
	Nodes                     []editNode
}

type editNotice struct {
	Ref               string `json:"ref"`
	Revision          int    `json:"revision"`
	Action            string `json:"action"`
	At                int64  `json:"at"`
	Confirmed         int    `json:"confirmed"`
	Skipped           int    `json:"skipped"`
	Missing           int    `json:"missing"`
	Unknown           int    `json:"unknown"`
	Retirement        string `json:"retirement,omitempty"`
	RetirementSkipped bool   `json:"retirementSkipped,omitempty"`
}

func (r *editReceipt) notice() editNotice {
	n := editNotice{Ref: store.OperationRef(r.ID), At: r.At, Action: r.Action, Revision: r.Target.Revision}
	for _, site := range r.Nodes {
		switch site.State {
		case store.Confirmed:
			n.Confirmed++
		case store.NotApplied:
			n.Missing++
		case "skipped":
			n.Skipped++
		default:
			n.Unknown++
		}
	}
	if n.Confirmed > 0 && r.Removed != nil && r.Removed.State != store.Confirmed {
		n.Retirement = r.Removed.Tag
		n.RetirementSkipped = r.Removed.State == store.NotApplied
	}
	return n
}

func (a *API) editLog() ([]editReceipt, error) {
	if a.archive == nil {
		return nil, nil
	}
	raw, err := a.archive.AdminState(a.fleet.scope(), "edits")
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var log []editReceipt
	err = json.Unmarshal(raw, &log)
	return log, err
}

func (a *API) saveEdits(log []editReceipt, changes map[string][]byte) error {
	if len(log) > 30 {
		keep := log[:30:30]
		for _, r := range log[30:] {
			if r.Draft || r.Unread || r.notice().Unknown > 0 || r.removalRecorded() {
				keep = append(keep, r)
			}
		}
		log = keep
	}
	var notice *editNotice
	for i := range log {
		if log[i].Unread {
			n := log[i].notice()
			notice = &n
			break
		}
	}
	if notice == nil {
		changes["edit.notice"] = nil
	} else {
		raw, err := json.Marshal(notice)
		if err != nil {
			return err
		}
		changes["edit.notice"] = raw
	}
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	changes["edits"] = raw
	return a.archive.SaveAdminBatch(a.fleet.scope(), changes)
}

func (a *API) localBasis() (store.Stamp, error) {
	a.fleet.mu.RLock()
	base := a.fleet.localStamp
	a.fleet.mu.RUnlock()
	_, s, err := a.cachedBackup()
	if err == errNoBackup && base.Digest == "" {
		return base, nil
	}
	if err != nil {
		return store.Stamp{}, err
	}
	stamp := s.Stamp()
	if base.Digest != "" && base != stamp {
		return store.Stamp{}, fmt.Errorf("local configuration changed, reopen the panel before editing")
	}
	return stamp, nil
}

func (a *API) beginEdit(edit store.Edit, next *store.Snapshot, health []NodeHealth, skip int) ([]editReceipt, error) {
	log, err := a.editLog()
	if err != nil {
		return nil, err
	}
	base, err := a.localBasis()
	if err != nil {
		return nil, err
	}
	actor, token := a.fleet.Tag(), a.fleet.Token()
	for _, c := range next.Clients {
		if c.UUID == token {
			actor = c.Tag
			break
		}
	}
	r := editReceipt{ID: edit.ID, Device: edit.Device, Actor: actor, Action: edit.Action, At: edit.At, Local: base, Target: edit.Target, Draft: true}
	for _, h := range health {
		site := editNode{ID: h.ID, UID: h.UID, Tag: h.Tag, State: "unknown"}
		if h.ID == skip {
			site.NewAddress, site.NewPort = h.Address, h.Port
			if !h.Online || h.Mismatch {
				site.State = store.NotApplied
			}
			r.Removed = &site
			continue
		}
		if !h.Online {
			site.State = "skipped"
		} else if n := next.Node(h.ID); n != nil && n.UID == h.UID && (h.Address != n.Address || h.Port != n.Port) {
			site.NewAddress, site.NewPort = n.Address, n.Port
		}
		r.Nodes = append(r.Nodes, site)
	}
	if skip > 0 {
		var removed rowRef
		if r.Removed == nil || json.Unmarshal(edit.Body, &removed) != nil || removed.UID != r.Removed.UID || removed.ID != skip {
			return nil, fmt.Errorf("node identity changed before deletion")
		}
	}
	blob, err := a.configFile(next)
	if err != nil {
		return nil, err
	}
	changes := map[string][]byte{"draft/" + edit.ID: blob, "draft": nil}
	log = append([]editReceipt{r}, log...)
	return log, a.saveEdits(log, changes)
}

func (f *Fleet) editStatus(n NodeAddress, r *editReceipt) string {
	raw, err := f.ask(n, "db.editStatus", map[string]string{"id": r.ID, "uid": n.UID, "network": f.network})
	var status struct {
		ID, UID, Network, State string
		Stamp                   store.Stamp
	}
	if err != nil || json.Unmarshal(raw, &status) != nil || status.ID != r.ID || status.UID != n.UID || status.Network != f.network {
		return "unknown"
	}
	if status.State == store.NotApplied {
		return store.NotApplied
	}
	if status.State == store.Confirmed && status.Stamp == r.Target {
		return store.Confirmed
	}
	return "unknown"
}

func (a *API) finishEdit(log []editReceipt, results []WriteResult) error {
	r := &log[0]
	r.Reported = true
	for i := range r.Nodes {
		site := &r.Nodes[i]
		for _, result := range results {
			if result.NodeID != site.ID {
				continue
			}
			switch {
			case result.OK:
				site.State = store.Confirmed
			case result.Unknown:
				r.Unread = true
			default:
				site.State = store.NotApplied
			}
			break
		}
	}
	if r.notice().Retirement != "" {
		r.Unread = true
	}
	_, err := a.commitEdits(log)
	return err
}

func (a *API) commitEdits(log []editReceipt) (bool, error) {
	changes := map[string][]byte{}
	var use *store.Snapshot
	var retired *editNode
	for i := range log {
		r := &log[i]
		if !r.Draft {
			continue
		}
		summary := r.notice()
		if summary.Confirmed == 0 && summary.Unknown > 0 {
			continue
		}
		key := "draft/" + r.ID
		if summary.Confirmed > 0 && use == nil {
			current, err := a.localBasis()
			if err != nil {
				return false, err
			}
			if current == r.Local {
				raw, err := a.archive.AdminState(a.fleet.scope(), key)
				if err != nil {
					return false, err
				}
				s, err := a.verifiedConfig(r.Target, raw)
				if err != nil {
					return false, err
				}
				use = s
				retired = r.Removed
				if retired != nil {
					rows := slices.DeleteFunc(a.fleet.Nodes(), func(n NodeAddress) bool { return n.ID == retired.ID && n.UID == retired.UID })
					data, err := json.Marshal(rows)
					if err != nil {
						return false, err
					}
					changes["nodes"] = data
				}
				changes["config"] = raw
			}
		}
		changes[key] = nil
		r.Draft = false
	}
	if err := a.saveEdits(log, changes); err != nil {
		return false, err
	}
	if use != nil {
		if retired != nil {
			a.fleet.forgetRemoved(retired.ID, retired.UID)
		}
		a.useConfig(use)
	}
	return use != nil, nil
}

func (a *API) observeEdits(health []NodeHealth) (bool, error) {
	log, err := a.editLog()
	if err != nil || len(log) == 0 {
		return false, err
	}
	known := map[string]NodeHealth{}
	for _, h := range health {
		if !h.Mismatch && h.UID != "" {
			known[h.UID] = h
		}
	}
	type query struct {
		site    *editNode
		node    NodeAddress
		receipt *editReceipt
	}
	var pending []query
	dirty := false
	tried := map[string]bool{}
	now := time.Now()
	for i := range log {
		r := &log[i]
		ref := store.OperationRef(r.ID)
		for j := range r.Nodes {
			site := &r.Nodes[j]
			if site.State != "unknown" {
				continue
			}
			if !r.Reported {
				r.Unread, r.Reported = true, true
				dirty = true
			}
			h, ok := known[site.UID]
			if !ok || h.ID != site.ID {
				continue
			}
			if h.Online && h.Network == a.fleet.network && h.Change != nil && h.Change.Ref == ref && h.stamp() == r.Target {
				site.State = store.Confirmed
				r.Unread = true
				dirty = true
				continue
			}
			if tried[site.UID] {
				continue
			}
			addr := h.NodeAddress
			if !h.Online {
				if site.NewAddress == "" || now.Before(a.nextAddressCheck) {
					continue
				}
				addr.Address, addr.Port = site.NewAddress, site.NewPort
			} else if h.Busy != "" || h.Network != a.fleet.network {
				continue
			}
			tried[site.UID] = true
			pending = append(pending, query{site, addr, r})
		}
	}
	if len(pending) > 0 {
		parallel(len(pending), func(i int) {
			q := pending[i]
			q.site.State = a.fleet.editStatus(q.node, q.receipt)
		})
		for _, q := range pending {
			if !known[q.site.UID].Online {
				a.nextAddressCheck = now.Add(30 * time.Second)
			}
			if q.site.State != "unknown" {
				q.receipt.Unread = true
				dirty = true
			}
		}
	}
	if !dirty {
		return false, nil
	}
	return a.commitEdits(log)
}

func (a *API) acknowledgeEdit(w http.ResponseWriter, r *http.Request) {
	var b editNotice
	if err := bindBody(r, &b); err != nil || b.Ref == "" || a.archive == nil {
		sendFail(w, fmt.Errorf("missing change reference"))
		return
	}
	a.transfer.Lock()
	defer a.transfer.Unlock()
	log, err := a.editLog()
	if err != nil {
		sendFail(w, err)
		return
	}
	for i := range log {
		if log[i].notice() == b {
			log[i].Unread = false
			if err := a.saveEdits(log, map[string][]byte{}); err != nil {
				sendFail(w, err)
				return
			}
			sendOK(w, nil)
			return
		}
	}
	sendFail(w, fmt.Errorf("unknown or unconfirmed change"))
}
