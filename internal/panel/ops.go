package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

const dbChunk = 1 << 20

func (a *API) opsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /panel/api/nodes/restartAll", a.restartAll)
	mux.HandleFunc("/panel/api/nodes/", a.nodeScoped)

	mux.HandleFunc("GET /panel/api/server/getDb", a.getDB)
	mux.HandleFunc("GET /panel/api/server/backup", a.backupStatus)
	mux.HandleFunc("GET /panel/api/server/operations", a.operations)
	mux.HandleFunc("POST /panel/api/server/operations/seen", a.acknowledgeEdit)
	mux.HandleFunc("POST /panel/api/server/restore/seen", a.acknowledgeRestore)
	mux.HandleFunc("GET /panel/api/server/restore", a.restoreStatus)
	mux.HandleFunc("POST /panel/api/server/restore", a.restoreDecision)
	mux.HandleFunc("POST /panel/api/server/importDB", a.importDB)
	mux.HandleFunc("POST /panel/api/server/sync", a.syncNetwork)
}

func (a *API) restartAll(w http.ResponseWriter, r *http.Request) {
	results, err := a.write(r, "restart", nil)
	if len(results) == 0 {
		sendFailWith(w, err, results)
		return
	}
	for i := range results {
		if !results[i].OK && !results[i].Skipped && brokeOffRestarting(results[i].Error) {
			results[i].OK = true
			results[i].Error, results[i].Code = "", ""
			results[i].Restarting = true
		}
	}
	for _, one := range results {
		if !one.OK && !one.Skipped {
			sendFailWith(w, fault.WithSubject(fault.Errorf(fault.Restart, "%s did not take the restart: %s", one.Tag, one.Error), one.Tag), results)
			return
		}
	}
	if ok, missing := a.fleet.Settled(results, settleWait); !ok {
		sendFailWith(w, fault.WithSubject(fault.Errorf(fault.Restart, "restart unverified on %s", missing), missing), results)
		return
	}
	sendOK(w, map[string]any{"nodes": results})
}

func brokeOffRestarting(text string) bool {
	for _, mark := range []string{
		"H3_NO_ERROR", "H3x0", "close", "closed", "EOF",
		"connection reset", "no recent network activity", "server closed",
	} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(mark)) {
			return true
		}
	}
	return false
}

func (a *API) nodeScoped(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/panel/api/nodes/"), "/"), "/")
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.Atoi(parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}

	switch parts[1] {
	case "logs":
		if len(parts) > 2 && parts[2] == "clear" {
			var want struct {
				Level string `json:"level"`
			}
			bindBody(r, &want)

			body, err := a.fleet.Ask(id, "logs.clear", map[string]any{"level": want.Level})
			if err != nil {
				sendFail(w, err)
				return
			}
			raw(w, body)
			return
		}

		download := len(parts) > 2 && parts[2] == "download"

		rows := 200
		if download {
			rows = 0
		} else if len(parts) > 2 {
			rows = atoiOr(parts[2], rows)
		}

		var want struct {
			Level string `json:"level"`
		}
		bindBody(r, &want)

		body, err := a.fleet.Ask(id, "logs", map[string]any{"rows": rows, "level": want.Level})
		if err != nil {
			sendFail(w, err)
			return
		}

		var lines []string
		json.Unmarshal(body, &lines)
		for i, line := range lines {
			lines[i] = toLocalTime(line)
		}

		if download {
			sendOK(w, strings.Join(lines, "\n"))
			return
		}
		sendOK(w, lines)

	case "history":
		if len(parts) > 2 && parts[2] == "export" {
			body, err := a.fleet.Ask(id, "history.export", nil)
			if err != nil {
				sendFail(w, err)
				return
			}
			raw(w, body)
			return
		}
		if len(parts) < 4 {
			http.NotFound(w, r)
			return
		}
		body, err := a.fleet.Ask(id, "history", map[string]any{
			"key":    parts[2],
			"bucket": atoiOr(parts[3], 2),
			"window": atoiOr(r.URL.Query().Get("window"), 0),
		})
		if err != nil {
			sendFail(w, err)
			return
		}
		raw(w, body)

	default:
		http.NotFound(w, r)
	}
}

const logStamp = "2006/01/02 15:04:05"

func toLocalTime(line string) string {
	if len(line) < len(logStamp) {
		return line
	}
	stamped, err := time.ParseInLocation(logStamp, line[:len(logStamp)], time.UTC)
	if err != nil {
		return line
	}
	return stamped.Local().Format(logStamp) + line[len(logStamp):]
}

type dbChunkReply struct {
	ID    string `json:"id"`
	Size  int64  `json:"size"`
	Chunk []byte `json:"chunk"`
	EOF   bool   `json:"eof"`
	Sum   string `json:"sum"`
}

func sumOf(blob []byte) string {
	digest := sha256.Sum256(blob)
	return hex.EncodeToString(digest[:])
}

func (a *API) pullDB(id int) ([]byte, error) {
	var out []byte
	var size int64
	copyID := ""
	for {
		body, err := a.fleet.Ask(id, "db.get", map[string]any{"offset": len(out), "id": copyID})
		if err != nil {
			return nil, err
		}
		var got dbChunkReply
		if err = json.Unmarshal(body, &got); err != nil {
			return nil, err
		}
		if copyID == "" {
			size, copyID = got.Size, got.ID
		}
		end := int64(len(out) + len(got.Chunk))
		if copyID == "" || got.ID != copyID || got.Size != size || size < 512 || size > store.MaxBackup || len(got.Chunk) == 0 || len(got.Chunk) > dbChunk || end > size || got.EOF != (end == size) {
			return nil, fault.Errorf(fault.Checksum, "invalid backup chunk from node %d", id)
		}
		out = append(out, got.Chunk...)
		if got.EOF {
			if sumOf(out) != got.Sum {
				return nil, fault.Errorf(fault.Checksum, "backup checksum mismatch on node %d", id)
			}
			return out, nil
		}
	}
}

func (a *API) stage(h NodeHealth, op string, blob []byte, sum string, stamp store.Stamp) error {
	if len(blob) == 0 || len(blob) > store.MaxBackup {
		return fault.Errorf(fault.Backup, "invalid backup size")
	}
	for offset := 0; offset < len(blob); offset += dbChunk {
		end := min(len(blob), offset+dbChunk)
		last := end == len(blob)
		data, err := a.fleet.ask(h.NodeAddress, "db.stage", map[string]any{
			"id": op, "base": h.stamp(), "offset": offset, "chunk": blob[offset:end], "eof": last, "sum": sum,
		})
		if err != nil {
			return err
		}
		var ack struct {
			ID     string
			Offset int
			Sum    string
			Stamp  store.Stamp
		}
		if err = json.Unmarshal(data, &ack); err != nil {
			return err
		}
		if ack.ID != op || ack.Offset != end || last && (ack.Sum != sum || ack.Stamp != stamp) {
			return fault.WithSubject(fault.Errorf(fault.Receipt, "invalid acknowledgement from %s", h.Tag), h.Tag)
		}
	}
	return nil
}

func (a *API) apply(h NodeHealth, op, mode, sum string, target store.Stamp, device string) (store.Operation, error) {
	requested := time.Now()
	body, err := a.fleet.ask(h.NodeAddress, "db.apply", map[string]any{"id": op, "mode": mode, "sum": sum, "target": target, "device": device})
	if err != nil {
		query := map[string]string{"id": op}
		if mode == "restore" {
			query["uid"], query["network"] = h.UID, a.fleet.network
		}
		requested = time.Now()
		body, err = a.fleet.ask(h.NodeAddress, "db.status", query)
		if err != nil {
			return store.Operation{}, err
		}
	}
	var ack store.Operation
	if err = json.Unmarshal(body, &ack); err != nil {
		return ack, err
	}
	want := store.Pending
	if mode == "sync" {
		want = store.Confirmed
	}
	if ack.ID != op || ack.Stamp != target || ack.State != want || device != "" && ack.Device != device {
		return ack, fault.WithSubject(fault.Errorf(fault.Receipt, "%s did not confirm the requested configuration", h.Tag), h.Tag)
	}
	ack.Deadline = localDeadline(ack, requested)
	return ack, nil
}

func (a *API) getDB(w http.ResponseWriter, r *http.Request) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	source := r.URL.Query().Get("source")
	var blob []byte
	var s *store.Snapshot
	var err error
	if source == "local" {
		blob, s, err = a.cachedBackup()
	} else {
		health := a.fleet.Health()
		var h *NodeHealth
		for i, n := range health {
			if n.Online && !n.Mismatch && n.PendingUntil == 0 && source == strconv.Itoa(n.ID) {
				h = &health[i]
				break
			}
		}
		if h == nil {
			w.Header().Set("X-QD-Code", string(fault.SyncSource))
			http.Error(w, "select an available source", http.StatusConflict)
			return
		}
		blob, s, err = a.verifiedBackup(*h)
	}
	if err != nil {
		w.Header().Set("X-QD-Code", string(adminCode(err, fault.Backup)))
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if s.Stamp().Digest != r.URL.Query().Get("digest") || strconv.Itoa(s.Revision) != r.URL.Query().Get("revision") {
		w.Header().Set("X-QD-Code", string(fault.Changed))
		http.Error(w, "configuration changed, refresh the list", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-QD-SHA256", sumOf(blob))
	w.Header().Set("Content-Length", strconv.Itoa(len(blob)))
	w.Header().Set("Content-Disposition", `attachment; filename="qd-network-`+time.Now().Format("2006-01-02_15-04-05")+`.db"`)
	w.Write(blob)
}
