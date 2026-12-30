package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"github.com/jaywehosl/qd/internal/store"
)

func (a *API) seenRestores() (map[string]string, error) {
	out := map[string]string{}
	if a.archive == nil {
		return out, nil
	}
	raw, err := a.archive.AdminState(a.fleet.scope(), "restore.seen")
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

func (a *API) acknowledgeRestore(w http.ResponseWriter, r *http.Request) {
	var requested map[string]string
	if err := bindBody(r, &requested); err != nil || len(requested) == 0 || a.archive == nil {
		sendFail(w, fmt.Errorf("missing restore references"))
		return
	}
	a.transfer.Lock()
	defer a.transfer.Unlock()
	seen, err := a.seenRestores()
	if err != nil {
		sendFail(w, err)
		return
	}
	next := map[string]string{}
	a.fleet.mu.RLock()
	for id, node := range a.fleet.nodes {
		if old := seen[node.UID]; old != "" {
			next[node.UID] = old
		}
		h := a.fleet.seen[id]
		ref := requested[node.UID]
		if ref != "" && h.UID == node.UID && !h.Mismatch && h.Restore != nil && h.Restore.State != store.Pending && h.Restore.Ref == ref {
			next[node.UID] = ref
		}
	}
	a.fleet.mu.RUnlock()
	raw, err := json.Marshal(next)
	if err == nil {
		err = a.archive.SaveAdminState(a.fleet.scope(), "restore.seen", raw)
	}
	if err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, next)
}

type journalResult struct {
	Before    *store.Stamp       `json:"before,omitempty"`
	Discarded *store.Stamp       `json:"discarded,omitempty"`
	Details   []store.Difference `json:"details,omitempty"`
	State     string             `json:"state"`
	Reason    string             `json:"reason,omitempty"`
	Revision  int                `json:"revision"`
	Digest    string             `json:"digest"`
	Finished  int64              `json:"finished,omitempty"`
	Nodes     []string           `json:"nodes"`
}

type journalGroup struct {
	Retirement        string             `json:"retirement,omitempty"`
	RetirementSkipped bool               `json:"retirementSkipped,omitempty"`
	Ref               string             `json:"ref"`
	Actor             string             `json:"actor"`
	At                int64              `json:"at"`
	Device            string             `json:"device"`
	Action            string             `json:"action"`
	Details           []store.Difference `json:"details,omitempty"`
	Results           []journalResult    `json:"results"`
}

type recorded struct{ ref, uid string }

func (a *API) restoreLog(index map[string]*journalGroup, present map[recorded]store.JournalEntry) ([]*journalGroup, error) {
	if a.archive == nil {
		return nil, nil
	}
	data, err := a.archive.AdminRestores(a.fleet.scope())
	if err != nil {
		return nil, err
	}
	var groups []*journalGroup
	seen := map[string]bool{}
	updates := map[string][]byte{}
	for position, raw := range data {
		var r restoreReceipt
		if err = json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		ref := store.OperationRef(r.ID)
		if seen[ref] {
			continue
		}
		seen[ref] = true
		e := index[ref]
		if e == nil {
			e = &journalGroup{Ref: ref, At: r.At, Device: r.Device, Actor: r.Actor, Action: "restore"}
			groups = append(groups, e)
		}
		changed := false
		for i := range r.Nodes {
			n := &r.Nodes[i]
			if latest, ok := present[recorded{ref, n.UID}]; ok {
				if position > 0 && n.State == "unknown" && latest.Action == "restore" && latest.Finished > 0 {
					got := store.Operation{ID: r.ID, Device: latest.Device, State: latest.State, Stamp: store.Stamp{Revision: latest.Revision, Digest: latest.Digest}}
					if r.matches(n, got) && (got.State == store.Confirmed || got.State == store.Reverted) {
						n.State, n.Actual, n.Finished, n.Reason = got.State, got.Stamp, latest.Finished, latest.Reason
						n.Error, n.Code, n.Deadline = "", "", 0
						changed = true
					}
				}
				continue
			}
			actual := n.Actual
			if actual.Digest == "" {
				actual = r.Target
			}
			entry := store.JournalEntry{Before: &n.Before, RestoreResult: store.RestoreResult{State: n.State, At: r.At, Finished: n.Finished, Reason: n.Reason, Revision: actual.Revision, Digest: actual.Digest}}
			if n.State == store.Reverted {
				entry.Discarded = &r.Target
			}
			e.add(entry, n.Tag)
		}
		for _, tag := range r.Skipped {
			e.add(store.JournalEntry{RestoreResult: store.RestoreResult{State: "skipped", At: r.At, Revision: r.Target.Revision, Digest: r.Target.Digest}}, tag)
		}
		if changed {
			updates["restore/"+r.ID], err = json.Marshal(r)
			if err != nil {
				return nil, err
			}
		}
	}
	if len(updates) > 0 {
		if err = a.archive.SaveAdminBatch(a.fleet.scope(), updates); err != nil {
			return nil, err
		}
	}
	return groups, nil
}

func equalStamp(a, b *store.Stamp) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func (g *journalGroup) add(e store.JournalEntry, tag string) {
	g.At = min(g.At, e.At)
	if g.Action != "restore" && g.Action != "sync" {
		if len(e.Details) > 0 {
			g.Details = e.Details
		}
		e.Details = nil
	}
	for i := range g.Results {
		r := &g.Results[i]
		if r.State == e.State && r.Reason == e.Reason && r.Digest == e.Digest && r.Revision == e.Revision && equalStamp(r.Before, e.Before) && equalStamp(r.Discarded, e.Discarded) {
			r.Nodes = append(r.Nodes, tag)
			r.Finished = max(r.Finished, e.Finished)
			if len(e.Details) > 0 {
				r.Details = e.Details
			}
			return
		}
	}
	g.Results = append(g.Results, journalResult{Before: e.Before, Discarded: e.Discarded, Details: e.Details, State: e.State, Reason: e.Reason, Revision: e.Revision, Digest: e.Digest, Finished: e.Finished, Nodes: []string{tag}})
}

func (a *API) operations(w http.ResponseWriter, r *http.Request) {
	health := a.fleet.Health()
	if a.transfer.TryLock() {
		updated, err := false, a.observeRestore(health)
		if err == nil {
			updated, err = a.observeEdits(health)
		}
		a.transfer.Unlock()
		if err != nil {
			sendFail(w, err)
			return
		}
		if updated {
			health = a.fleet.Health()
		}
	}
	local, err := a.editLog()
	if err != nil {
		sendFail(w, err)
		return
	}
	logs := make([][]store.JournalEntry, len(health))
	parallel(len(health), func(i int) {
		n := health[i]
		if !n.Online || n.Mismatch || n.Network != a.fleet.network || r.Context().Err() != nil {
			return
		}
		body, err := a.fleet.ask(n.NodeAddress, "admin.history", nil)
		if err == nil && json.Unmarshal(body, &logs[i]) != nil {
			logs[i] = nil
		}
	})
	index := map[string]*journalGroup{}
	present := map[recorded]store.JournalEntry{}
	groups := []*journalGroup{}
	missing := []string{}
	for i, rows := range logs {
		tag := health[i].Tag
		if rows == nil {
			missing = append(missing, tag)
			continue
		}
		for _, entry := range rows {
			present[recorded{entry.Ref, health[i].UID}] = entry
			e := index[entry.Ref]
			if e == nil {
				e = &journalGroup{Ref: entry.Ref, Actor: entry.Actor, At: entry.At, Device: entry.Device, Action: entry.Action}
				groups = append(groups, e)
				index[entry.Ref] = e
			}
			e.add(entry, tag)
		}
	}
	for _, delivery := range local {
		ref := store.OperationRef(delivery.ID)
		e := index[ref]
		if e == nil {
			e = &journalGroup{Ref: ref, Actor: delivery.Actor, At: delivery.At, Device: delivery.Device, Action: delivery.Action}
			groups = append(groups, e)
		}
		notice := delivery.notice()
		e.Retirement, e.RetirementSkipped = notice.Retirement, notice.RetirementSkipped
		for _, n := range delivery.Nodes {
			if _, ok := present[recorded{ref, n.UID}]; !ok {
				entry := store.JournalEntry{RestoreResult: store.RestoreResult{State: n.State, At: delivery.At, Revision: delivery.Target.Revision, Digest: delivery.Target.Digest}}
				if n.State != "skipped" && delivery.Local.Digest != "" {
					entry.Before = &delivery.Local
				}
				e.add(entry, n.Tag)
			}
		}
	}
	restores, err := a.restoreLog(index, present)
	if err != nil {
		sendFail(w, err)
		return
	}
	groups = append(groups, restores...)
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].At > groups[j].At
	})
	var device []byte
	if a.archive != nil {
		device, _ = a.archive.AdminState(a.fleet.scope(), "device")
	}
	sendOK(w, map[string]any{"entries": groups, "missing": missing, "device": string(device)})
}
