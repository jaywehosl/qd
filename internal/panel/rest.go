package panel

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/update"
)

func (a *API) restRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/panel/api/nodes/probe/", a.nodeProbe)
	mux.HandleFunc("/panel/api/nodes/setEnable/", a.nodeSetEnable)

	mux.HandleFunc("/panel/api/clients/resetTraffic/", a.resetTraffic)
	mux.HandleFunc("/panel/api/clients/groups/members", a.groupMembers)

	mux.HandleFunc("/panel/api/clients/devices/block", a.clientOp("devices.block"))
	mux.HandleFunc("/panel/api/clients/devices/forget", a.clientOp("devices.forget"))
	mux.HandleFunc("/panel/api/clients/addresses/forget", a.clientOp("addresses.forget"))
	mux.HandleFunc("/panel/api/clients/exits/forget", a.clientOp("exits.forget"))

	mux.HandleFunc("/panel/api/network/key", a.networkKey)
}

func (a *API) nodeProbe(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(lastPathSegment(r.URL.Path))
	if err != nil {
		sendFail(w, err)
		return
	}

	var req struct{ UID string }
	if err := bindBody(r, &req); err != nil {
		sendFail(w, err)
		return
	}
	a.fleet.mu.RLock()
	n, known := a.fleet.nodes[id]
	a.fleet.mu.RUnlock()
	if !known || req.UID != "" && n.UID != req.UID {
		sendFail(w, fault.New(fault.Changed, "node changed before probe"))
		return
	}
	h := a.fleet.inspect(n)
	sendOK(w, map[string]any{
		"status": h.Status, "latencyMs": h.LatencyMs, "version": h.Version,
		"code": h.Code, "error": h.Error,
	})
}

func (a *API) nodeSetEnable(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(lastPathSegment(r.URL.Path))
	if err != nil || id <= 0 {
		sendFail(w, fmt.Errorf("invalid node id"))
		return
	}

	var body struct {
		rowRef
		Enable bool `json:"enable"`
	}
	if err := bindBody(r, &body); err != nil {
		sendFail(w, err)
		return
	}

	body.ID = id
	results, err := a.write(r, "nodes.save", body)
	if err != nil {
		sendFailWith(w, err, results)
		return
	}
	sendOK(w, map[string]any{"nodes": results})
}

func (a *API) groupDelete(w http.ResponseWriter, r *http.Request) {
	var body rowRef
	if err := bindBody(r, &body); err != nil {
		sendFail(w, err)
		return
	}

	view, err := a.view()
	if err != nil {
		sendFail(w, err)
		return
	}
	affected := 0
	for _, c := range view.Clients {
		if c.GroupID == body.ID {
			affected++
		}
	}

	results, err := a.write(r, "groups.delete", body)
	if err != nil {
		sendFailWith(w, err, results)
		return
	}
	sendOK(w, map[string]any{"affected": affected, "nodes": results})
}

func (a *API) groupMembers(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EditBase string `json:"editBase"`
		Group    int    `json:"group"`
		Clients  []int  `json:"clients"`
	}
	if err := bindBody(r, &body); err != nil {
		sendFail(w, err)
		return
	}

	if results, err := a.write(r, "groups.members", body); err != nil {
		sendFailWith(w, err, results)
		return
	}
	sendOK(w, map[string]any{"moved": len(body.Clients)})
}

func (a *API) clientOp(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		if err := bindBody(r, &body); err != nil {
			sendFail(w, err)
			return
		}
		if numberOf(body["clientId"]) <= 0 {
			sendFail(w, fmt.Errorf("no client id"))
			return
		}

		results, err := a.write(r, op, body)
		if err != nil {
			sendFailWith(w, err, results)
			return
		}
		sendOK(w, map[string]any{"nodes": results})
	}
}

func (a *API) networkKey(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"key": hex.EncodeToString(a.fleet.key[:]), "version": update.Version}

	if token := a.fleet.Token(); token != "" {
		out["adminUuid"] = token
		tag := a.fleet.Tag()
		if tag == "" {
			if view, err := a.view(); err == nil {
				for _, row := range view.Clients {
					if row.UUID == token {
						tag = row.Tag
						break
					}
				}
			}
		}
		out["adminTag"] = tag
	}
	sendOK(w, out)
}

func (a *API) resetTraffic(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(lastPathSegment(r.URL.Path))
	var ref rowRef
	if err := bindBody(r, &ref); err != nil {
		sendFail(w, err)
		return
	}

	view, err := a.view()
	if err != nil {
		sendFail(w, err)
		return
	}
	wanted := []uint32{}
	for _, c := range view.Clients {
		if c.ID == id && c.UUID != "" {
			wanted = append(wanted, qdcrypt.SessionID(c.UUID))
		}
	}
	if len(wanted) == 0 {
		sendFail(w, fmt.Errorf("no client %d", id))
		return
	}

	results, err := a.write(r, "sessions.reset", map[string]any{"sessions": wanted, "clientId": id, "uid": ref.UID, "editBase": ref.EditBase})
	if err != nil {
		sendFailWith(w, err, results)
		return
	}
	sendOK(w, map[string]any{"reset": len(wanted), "nodes": results})
}

func numberOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	}
	return 0
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func lastPathSegment(path string) string {
	trimmed := strings.TrimSuffix(path, "/")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}
