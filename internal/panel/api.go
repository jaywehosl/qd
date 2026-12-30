package panel

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/store"
)

type Prefs interface {
	Value(key string) (string, error)
	SetValue(key, value string) error
}

type API struct {
	vault            DeviceVault
	nextAddressCheck time.Time
	sshCheck         sync.Mutex
	transfer         sync.Mutex
	partialNonce     string
	saved            store.Stamp
	archive          adminArchive
	fleet            *Fleet
	prefs            Prefs
	cache            *cache
}

func NewAPI(fleet *Fleet, prefs Prefs) *API {
	archive, _ := prefs.(adminArchive)
	fleet.archive = archive
	return &API{fleet: fleet, prefs: prefs, cache: newCache(), archive: archive, vault: systemVault}
}

func (a *API) write(r *http.Request, op string, body any) ([]WriteResult, error) {
	return a.writeExcept(r, op, body, 0)
}

func (a *API) writeExcept(r *http.Request, op string, body any, skip int) ([]WriteResult, error) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	results, err := a.distribute(op, body, skip, r.Header.Get("X-QD-Partial"))
	a.cache.forget()
	return results, err
}

func (a *API) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/panel/api/nodes/list", a.nodesList)
	mux.HandleFunc("/panel/api/nodes/names", a.nodeNames)
	mux.HandleFunc("POST /panel/api/nodes/ssh/verify", a.verifySSH)
	mux.HandleFunc("POST /panel/api/nodes/ssh/forget", a.forgetSSH)
	mux.HandleFunc("GET /panel/api/nodes/ssh/saved", a.savedSSH)
	mux.HandleFunc("GET /panel/api/nodes/ssh/removed", a.removedSSH)
	mux.HandleFunc("POST /panel/api/nodes/retirement", a.checkRetirement)
	mux.HandleFunc("POST /panel/api/nodes/exclusions/seen", a.acknowledgeExclusions)
	mux.HandleFunc("POST /panel/api/nodes/ssh/remove", a.removeSSH)
	mux.HandleFunc("POST /panel/api/nodes/ssh/install", a.installSSH)
	mux.HandleFunc("POST /panel/api/nodes/ssh/status", a.installStatus)
	mux.HandleFunc("/panel/api/nodes/add", a.addNode)
	mux.HandleFunc("/panel/api/nodes/update/", a.updateNode)
	mux.HandleFunc("/panel/api/nodes/del/", a.remove("nodes.delete"))

	mux.HandleFunc("/panel/api/clients/groups", a.groupsList)
	mux.HandleFunc("/panel/api/clients/groups/save", a.save("groups.save"))
	mux.HandleFunc("/panel/api/clients/groups/delete", a.groupDelete)

	mux.HandleFunc("/panel/api/clients/list", a.clientsList)
	mux.HandleFunc("/panel/api/clients/list/paged", a.clientsPaged)
	mux.HandleFunc("/panel/api/clients/add", a.clientAdd)
	mux.HandleFunc("/panel/api/clients/update/", a.clientUpdate)
	mux.HandleFunc("/panel/api/clients/del/", a.remove("clients.delete"))

	a.extraRoutes(mux)
	a.opsRoutes(mux)
	a.restRoutes(mux)
}

func (a *API) save(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var row map[string]any
		if err := bindBody(r, &row); err != nil {
			sendFail(w, err)
			return
		}
		results, err := a.write(r, op, row)
		if err != nil {
			sendFailWith(w, err, results)
			return
		}
		sendOK(w, map[string]any{"nodes": results})
	}
}

type rowRef struct {
	ID       int    `json:"id"`
	UID      string `json:"uid"`
	EditBase string `json:"editBase"`
}

func (a *API) remove(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(lastPathSegment(r.URL.Path))
		if err != nil || n <= 0 {
			sendFail(w, fmt.Errorf("invalid object id"))
			return
		}
		var ref rowRef
		if err = bindBody(r, &ref); err != nil {
			sendFail(w, err)
			return
		}
		ref.ID = n
		skip := 0
		if op == "nodes.delete" {
			skip = n
		}
		results, err := a.writeExcept(r, op, ref, skip)
		if err != nil {
			sendFailWith(w, err, results)
			return
		}
		sendOK(w, map[string]any{"nodes": results})
	}
}

func (a *API) addNode(w http.ResponseWriter, r *http.Request) {
	a.writeNode(w, r, 0)
}

func (a *API) updateNode(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(lastPathSegment(r.URL.Path))
	if err != nil || id <= 0 {
		sendFail(w, fmt.Errorf("invalid node id"))
		return
	}
	a.writeNode(w, r, id)
}

func (a *API) writeNode(w http.ResponseWriter, r *http.Request, id int) {
	row := map[string]any{}
	if err := bindBody(r, &row); err != nil {
		sendFail(w, err)
		return
	}
	delete(row, "id")
	delete(row, "certPath")
	delete(row, "keyPath")
	if id > 0 {
		row["id"] = id
	}

	if id > 0 {
		delete(row, "uuid")
	}

	results, err := a.write(r, "nodes.save", row)
	if err != nil {
		sendFailWith(w, err, results)
		return
	}

	out := map[string]any{"nodes": results}
	if id == 0 && textOf(row["uuid"]) != "" {
		a.fleet.mu.RLock()
		if current := a.fleet.config; current != nil {
			for _, n := range current.Nodes {
				if n.UUID == textOf(row["uuid"]) && n.Address == textOf(row["address"]) {
					out["created"] = rowRef{ID: n.ID, UID: n.UID, EditBase: current.Stamp().EditBase()}
					break
				}
			}
		}
		a.fleet.mu.RUnlock()
	}
	sendOK(w, out)
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (a *API) nodesList(w http.ResponseWriter, r *http.Request) {
	rows, _, _ := a.nodeRowsWithCounts()
	sendOK(w, rows)
}

func (a *API) acknowledgeExclusions(w http.ResponseWriter, r *http.Request) {
	var req struct{ Ref string }
	if a.archive == nil || bindBody(r, &req) != nil || req.Ref == "" {
		sendFail(w, fault.New(fault.Changed, "missing node list reference"))
		return
	}
	a.fleet.probes.Lock()
	defer a.fleet.probes.Unlock()
	scope := a.fleet.scope()
	raw, err := a.archive.AdminState(scope, "nodes.excluded")
	if err != nil {
		sendFail(w, err)
		return
	}
	if len(raw) != 0 && sumOf(raw) != req.Ref {
		sendFail(w, fault.New(fault.Changed, "the node list has changed again"))
		return
	}
	if err := a.archive.SaveAdminBatch(scope, map[string][]byte{"nodes.excluded": nil}); err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, nil)
}

func (a *API) nodeNames(w http.ResponseWriter, r *http.Request) {
	sendOK(w, map[string]any{
		"ingress": netstate.PoolFor(netstate.RoleIngress),
		"egress":  netstate.PoolFor(netstate.RoleEgress),
	})
}

func (a *API) nodeRowsWithCounts() ([]map[string]any, int, string) {
	health := a.fleet.readHealth()
	local, verified := a.fleet.stamps()
	if verified.Revision > local.Revision && local.Digest != "" && a.transfer.TryLock() {
		a.followEdit(health)
		a.transfer.Unlock()
		local, verified = a.fleet.stamps()
	}
	top := 0
	stamps := make([]any, 0, len(health)+2)
	stamps = append(stamps, local, verified)
	for _, h := range health {
		top = max(top, h.Revision)
		stamps = append(stamps, []any{h.ID, h.UID, h.ObservedUID, h.stamp(), h.Online, h.Mismatch, h.Joining, h.PendingUntil, h.RestoreSplit, h.MembershipPending, h.Code})
	}
	raw, _ := json.Marshal(stamps)
	signature := sumOf(raw)
	a.cache.observe(signature)

	seen, _ := a.seenRestores()
	rows := make([]map[string]any, 0, len(health))
	for _, h := range health {
		blob, err := json.Marshal(h)
		if err != nil {
			continue
		}
		var row map[string]any
		if json.Unmarshal(blob, &row) != nil {
			continue
		}
		if h.Online && !h.Mismatch && h.Restore != nil && h.Restore.State != store.Pending && h.Restore.Ref != "" && seen[h.UID] != h.Restore.Ref {
			row["restoreUnread"] = true
		}
		if h.Online && !h.Mismatch && h.PendingUntil == 0 && local.Digest != "" && h.stamp() != local && h.stamp() != verified {
			row["localCopy"] = local
		}
		rows = append(rows, row)
	}

	if len(rows) > 0 && a.archive != nil {
		if raw, err := a.archive.AdminState(a.fleet.scope(), "nodes.excluded"); err == nil && len(raw) > 0 {
			var excluded []excludedSite
			if json.Unmarshal(raw, &excluded) == nil && len(excluded) > 0 {
				rows[0]["exclusions"] = map[string]any{"ref": sumOf(raw), "nodes": excluded}
			}
		}
		if raw, err := a.archive.AdminState(a.fleet.scope(), "edit.notice"); err == nil && len(raw) > 0 {
			var notice editNotice
			if json.Unmarshal(raw, &notice) == nil {
				rows[0]["editNotice"] = notice
			}
		}
	}
	a.countPerNode(rows)
	return rows, top, signature
}

func (a *API) countPerNode(rows []map[string]any) {
	view, err := a.view()
	if err != nil {
		return
	}
	last := lastEntrances(view)
	nodeOfEntry := map[int]int{}
	for _, e := range view.Entrypoints {
		nodeOfEntry[e.ID] = e.NodeID
	}
	groups := map[int]*netstate.Group{}
	for i, g := range view.Groups {
		groups[g.ID] = &view.Groups[i]
	}
	exits := []int{}
	for _, n := range view.Nodes {
		if n.Role == netstate.RoleEgress {
			exits = append(exits, n.ID)
		}
	}
	live := a.sessions()
	reach := map[int]int{}
	online := map[int]int{}
	for _, c := range view.Clients {
		g := groups[c.GroupID]
		if g == nil {
			continue
		}
		here := map[int]bool{}
		for _, id := range g.EntrypointIDs {
			here[nodeOfEntry[id]] = true
		}
		if len(here) > 0 && c.MayExit(g) {
			for _, id := range exits {
				here[id] = true
			}
		}
		on := live[qdcrypt.SessionID(c.UUID)].On
		for node := range here {
			reach[node]++
			if on[node] {
				online[node]++
			}
		}
	}

	for _, row := range rows {
		id := int(numberOf(row["id"]))
		row["clientCount"] = reach[id]
		row["onlineCount"] = online[id]
		if n := view.Node(id); n != nil && n.UID == textOf(row["uid"]) && view.EditBase == textOf(row["editBase"]) {
			affected := last[id]
			if affected == nil {
				affected = []affectedGroup{}
			}
			row["lastEntryGroups"] = affected
		}
	}
}

type affectedGroup struct {
	Tag     string `json:"tag"`
	Clients int    `json:"clients"`
}

func lastEntrances(view *store.PanelView) map[int][]affectedGroup {
	available := entrypointAddresses(view)
	owner := make(map[int]int, len(available))
	for _, e := range view.Entrypoints {
		if _, ok := available[e.ID]; ok {
			owner[e.ID] = e.NodeID
		}
	}
	counts := make(map[int]int)
	for _, c := range view.Clients {
		counts[c.GroupID]++
	}
	last := make(map[int][]affectedGroup)
	for _, g := range view.Groups {
		only := 0
		for _, id := range g.EntrypointIDs {
			n := owner[id]
			if n == 0 {
				continue
			}
			if only != 0 && only != n {
				only = 0
				break
			}
			only = n
		}
		if only != 0 {
			last[only] = append(last[only], affectedGroup{Tag: g.Tag, Clients: counts[g.ID]})
		}
	}
	return last
}

func bindBody(r *http.Request, dst any) error {
	err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func sendOK(w http.ResponseWriter, obj any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "msg": "", "obj": obj})
}

func raw(w http.ResponseWriter, obj json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"success": true, "msg": "", "obj": obj})
}

func sendFail(w http.ResponseWriter, err error) {
	sendFailWith(w, err, nil)
}

func adminCode(err error, fallback fault.Code) fault.Code {
	if code := fault.Of(err); code.Admin() {
		return code
	}
	return fallback
}

func sendFailWith(w http.ResponseWriter, err error, results []WriteResult) {
	w.Header().Set("Content-Type", "application/json")
	body := map[string]any{"success": false, "msg": err.Error(), "code": adminCode(err, fault.Admin)}
	if subject := fault.Subject(err); subject != "" {
		body["subject"] = subject
	}
	var merge *store.MergeConflict
	var conflict *editConflict
	var p *partialError
	switch {
	case errors.As(err, &merge):
		body["code"], body["obj"] = fault.Selection, map[string]any{"conflict": merge}
	case errors.As(err, &conflict):
		body["code"], body["editConflict"] = fault.Changed, conflict
	case errors.As(err, &p):
		body["code"], body["partial"] = fault.Partial, p
	default:
		body["obj"] = map[string]any{"nodes": results}
	}
	json.NewEncoder(w).Encode(body)
}
