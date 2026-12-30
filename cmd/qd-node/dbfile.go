//go:build linux

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

const (
	dbChunk      = 1 << 20
	snapshotKeep = 10 * time.Minute
)

func (state *controlState) dbRead(req request) response {
	var body struct {
		Offset int64  `json:"offset"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil || body.Offset < 0 {
		return response{Error: "invalid backup request"}
	}

	if body.Offset == 0 {
		state.sweepSnapshots()
		raw := make([]byte, 8)
		rand.Read(raw)
		body.ID = hex.EncodeToString(raw)
		if p, err := state.data().Pending(); err != nil {
			return rejected(err)
		} else if p != nil {
			return response{Code: fault.Awaiting, Error: "restore awaits confirmation"}
		}
		config, err := state.data().Snapshot()
		if err != nil {
			return rejected(err)
		}
		if err := config.Export(state.snapshot(body.ID)); err != nil {
			return rejected(err)
		}
	}
	if _, err := hex.DecodeString(body.ID); err != nil || len(body.ID) != 16 {
		return response{OK: false, Error: "no such copy"}
	}
	snapshot := state.snapshot(body.ID)

	file, err := os.Open(snapshot)
	if err != nil {
		return rejected(err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return rejected(err)
	}

	if info.Size() > store.MaxBackup || body.Offset >= info.Size() {
		return response{Code: fault.Checksum, Error: "invalid snapshot size or offset"}
	}
	buf := make([]byte, dbChunk)
	n, err := file.ReadAt(buf, body.Offset)
	if err != nil && n == 0 && body.Offset < info.Size() {
		return rejected(err)
	}

	done := body.Offset+int64(n) >= info.Size()
	answer := map[string]any{
		"id":    body.ID,
		"size":  info.Size(),
		"chunk": buf[:n],
		"eof":   done,
	}
	if done {
		answer["sum"] = sumOf(snapshot)
		defer os.Remove(snapshot)
		fmt.Printf("database   copy out: %d B\n", info.Size())
	}

	return reply(req, answer)
}

func (state *controlState) snapshot(id string) string {
	return state.dbPath + ".snapshot." + id
}

func (state *controlState) sweepSnapshots() {
	held, _ := filepath.Glob(state.dbPath + ".snapshot*")
	for _, path := range held {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) > snapshotKeep {
			os.Remove(path)
		}
	}
}

func sumOf(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return ""
	}
	return hex.EncodeToString(digest.Sum(nil))
}

type incomingDB struct {
	id, auth, sum string
	base          store.Stamp
	offset        int64
	until         time.Time
	snapshot      *store.Snapshot
}

func (state *controlState) dropUpload() {
	if u := state.upload; u != nil {
		os.Remove(state.snapshot(u.id))
		state.upload = nil
	}
}

func (state *controlState) expireUpload(id string, at time.Time) {
	time.AfterFunc(time.Until(at), func() {
		state.admin.Lock()
		defer state.admin.Unlock()
		if u := state.upload; u != nil && u.id == id {
			if time.Now().Before(u.until) {
				state.expireUpload(id, u.until)
				return
			}
			state.dropUpload()
		}
	})
}

func (state *controlState) dbWrite(req request) response {
	var body struct {
		ID     string      `json:"id"`
		Offset int64       `json:"offset"`
		Chunk  []byte      `json:"chunk"`
		EOF    bool        `json:"eof"`
		Sum    string      `json:"sum"`
		Base   store.Stamp `json:"base"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return rejected(err)
	}
	id, err := uuid.Parse(body.ID)
	if state.lease.mode == "edit" || state.requireLease(req.Auth, body.ID, state.lease.mode) != nil {
		return response{Code: fault.Busy, Error: "no valid transfer reservation"}
	}
	if err != nil || id == uuid.Nil || id.String() != body.ID || body.Offset < 0 || len(body.Chunk) == 0 || len(body.Chunk) > dbChunk || body.Offset > store.MaxBackup-int64(len(body.Chunk)) {
		return response{Code: fault.Checksum, Error: "invalid copy id, offset or size"}
	}
	if body.Offset == 0 {
		if p, err := state.data().Pending(); err != nil {
			return rejected(err)
		} else if p != nil {
			return response{Code: fault.Awaiting, Error: "restore awaits confirmation"}
		}
		if state.upload != nil && time.Now().Before(state.upload.until) && (state.upload.id != body.ID || state.upload.auth != req.Auth) {
			return response{Code: fault.Busy, Error: "another transfer is in progress"}
		}
		current, err := state.data().Snapshot()
		if err != nil {
			return rejected(err)
		}
		if current.Stamp() != body.Base {
			return response{Code: fault.Changed, Error: "the target changed, refresh before copying"}
		}
		state.sweepSnapshots()
		state.dropUpload()
		state.upload = &incomingDB{id: body.ID, auth: req.Auth, base: body.Base}
	}
	u := state.upload
	if u == nil || u.id != body.ID || u.auth != req.Auth || u.offset != body.Offset || u.snapshot != nil || (body.Offset > 0 && time.Now().After(u.until)) {
		return response{Code: fault.Checksum, Error: "stale or out of order transfer"}
	}
	u.until = time.Now().Add(2 * time.Minute)
	if body.Offset == 0 {
		state.expireUpload(u.id, u.until)
	}
	path := state.snapshot(u.id)
	flags := os.O_WRONLY
	if body.Offset == 0 {
		flags |= os.O_CREATE | os.O_EXCL
		os.Remove(path)
	}
	file, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return rejected(err)
	}
	_, err = file.WriteAt(body.Chunk, body.Offset)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		state.upload = nil
		return rejected(err)
	}
	u.offset += int64(len(body.Chunk))
	if !body.EOF {
		return reply(req, map[string]any{"id": u.id, "offset": u.offset})
	}
	defer os.Remove(path)
	defer os.Remove(path + "-wal")
	defer os.Remove(path + "-shm")
	state.upload = nil
	if len(body.Sum) != 64 || sumOf(path) != body.Sum {
		return response{Code: fault.Checksum, Error: "invalid backup checksum"}
	}
	snap, err := store.ReadBackup(path)
	if err != nil {
		return rejected(err)
	}
	if err = snap.Check(state.key, req.Auth); err != nil {
		return rejected(err)
	}
	self := snap.Node(state.id)
	current, ok := state.selfRow()
	if !ok || self == nil || self.UUID != state.uuid || !strings.EqualFold(self.Address, current.Address) || self.Port != current.Port ||
		self.TLSAuthority() != current.TLSAuthority() || self.Role != current.Role || self.NATSlot != current.NATSlot {
		return response{Code: fault.OtherNetwork, Error: "the backup changes this node's identity, domain, port, role, NAT slot or TLS authority"}
	}
	self.Authority, self.CertPath, self.KeyPath = current.Authority, current.CertPath, current.KeyPath
	u.snapshot = snap
	u.sum = body.Sum
	state.upload = u
	return reply(req, map[string]any{"id": u.id, "offset": u.offset, "sum": body.Sum, "stamp": snap.Stamp()})
}

func operationReply(req request, op store.Operation) response {
	if op.State == store.Pending {
		op.ServerTime = time.Now().UnixMilli()
	}
	return reply(req, op)
}

func (state *controlState) dbCommand(req request) response {
	var b struct {
		UID, Network string
		Retirement   bool        `json:"retirement"`
		Device       string      `json:"device"`
		ID           string      `json:"id"`
		Base         store.Stamp `json:"base"`
		Target       store.Stamp `json:"target"`
		Mode         string      `json:"mode"`
		Sum          string      `json:"sum"`
	}
	if err := json.Unmarshal(req.Body, &b); err != nil {
		return rejected(err)
	}
	db := state.data()
	if req.Op == "db.removed" {
		nodes, err := db.RemovedNodes(b.Base, b.Target)
		if err != nil {
			return rejected(err)
		}
		return reply(req, nodes)
	}
	if req.Op == "db.ancestor" {
		c, err := db.Snapshot()
		if err != nil {
			return rejected(err)
		}
		if c.Stamp() != b.Target {
			return response{Code: fault.Changed, Error: "source changed"}
		}
		found, err := db.DescendsFrom(b.Target, b.Base)
		if err != nil {
			return rejected(err)
		}
		return reply(req, map[string]bool{"found": found})
	}
	if _, err := uuid.Parse(b.ID); err != nil {
		return response{Code: fault.Receipt, Error: "invalid operation"}
	}
	if req.Op == "db.editStatus" || b.UID != "" || b.Network != "" {
		current, err := db.Snapshot()
		if err != nil {
			return rejected(err)
		}
		self := current.Node(state.id)
		if self == nil || self.UID != b.UID || current.NetworkID() != b.Network {
			return response{Code: fault.OtherNetwork, Error: "the operation belongs to a different node or network"}
		}
		if req.Op == "db.editStatus" && b.Retirement {
			retired := db.RetirementMatches(state.id, self.UID, state.uuid, b.ID, b.Network)
			return reply(req, map[string]any{"id": b.ID, "uid": self.UID, "network": b.Network, "retired": retired})
		}
	}
	if req.Op == "db.editStatus" {
		result := store.Confirmed
		stamp, err := db.EditResult(b.ID)
		if errors.Is(err, sql.ErrNoRows) {
			result = store.NotApplied
			if state.lease.id == b.ID && state.lease.active() {
				result = store.Pending
			}
		} else if err != nil {
			return rejected(err)
		}
		return reply(req, map[string]any{"id": b.ID, "uid": b.UID, "network": b.Network, "state": result, "stamp": stamp})
	}
	if req.Op == "db.discard" || req.Op == "db.rollback" {
		if u := state.upload; u != nil && u.auth == req.Auth && u.id == b.ID {
			state.dropUpload()
		}
		if req.Op == "db.discard" {
			return reply(req, map[string]bool{"discarded": true})
		}
	}
	if req.Op == "db.status" {
		op, err := db.Operation(b.ID)
		if errors.Is(err, sql.ErrNoRows) && (state.upload == nil || state.upload.id != b.ID) {
			return reply(req, store.Operation{ID: b.ID, State: store.NotApplied})
		}
		if err != nil {
			return rejected(err)
		}
		return operationReply(req, op)
	}
	if req.Op == "db.confirm" || req.Op == "db.rollback" {
		op, err := state.resolveDB(b.ID, req.Auth, req.Op == "db.confirm")
		if err != nil {
			return rejected(err)
		}
		return operationReply(req, op)
	}
	if op, err := db.Operation(b.ID); err == nil {
		return operationReply(req, op)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return rejected(err)
	}
	u := state.upload
	if u == nil || u.snapshot == nil || u.auth != req.Auth || u.id != b.ID || u.sum != b.Sum || time.Now().After(u.until) {
		return response{Code: fault.Receipt, Error: "missing or expired transfer"}
	}
	if err := state.requireLease(req.Auth, b.ID, b.Mode); err != nil {
		return rejected(err)
	}
	defer func() { state.upload = nil }()
	op := store.Operation{ID: b.ID, Stamp: b.Target, Device: b.Device}
	switch b.Mode {
	case "restore":
		if b.Target.Revision <= u.snapshot.Revision {
			return response{Code: fault.Changed, Error: "invalid restore revision"}
		}
		current, err := db.Snapshot()
		if err != nil {
			return rejected(err)
		}
		if err = current.SameNodes(u.snapshot); err != nil {
			return rejected(err)
		}
		op.State = store.Pending
		op.Deadline = time.Now().Add(2 * time.Minute).UnixMilli()
	case "sync":
		op.State = store.Confirmed
	default:
		return response{Error: "unknown transfer mode"}
	}
	was, err := db.NetworkSettings()
	if err != nil {
		return rejected(err)
	}
	if op, err = db.Apply(u.snapshot, u.base, op, req.Auth); err != nil {
		return rejected(err)
	}
	if op.State == store.Pending {
		state.watchRestore(op)
	}
	state.reloadDB(was, op.State == store.Confirmed)
	return operationReply(req, op)
}

func (state *controlState) watchRestore(op store.Operation) {
	time.AfterFunc(time.Until(time.UnixMilli(op.Deadline)), func() {
		state.admin.Lock()
		defer state.admin.Unlock()
		if p, err := state.data().Pending(); err == nil && (p == nil || p.ID != op.ID) {
			return
		}
		if _, err := state.resolveDB(op.ID, "", false); err != nil {
			fmt.Printf("database   rollback failed: %v\n", err)
			op.Deadline = time.Now().Add(3 * time.Second).UnixMilli()
			state.watchRestore(op)
		}
	})
}

func (state *controlState) resolveDB(id, admin string, confirm bool) (store.Operation, error) {
	db := state.data()
	before, err := db.Operation(id)
	if err != nil || before.State != store.Pending {
		return before, err
	}
	was, err := db.NetworkSettings()
	if err != nil {
		return store.Operation{}, err
	}
	op, err := db.Resolve(id, admin, confirm)
	if err != nil {
		return store.Operation{}, err
	}
	if op.State == store.Confirmed {
		if op.Restarting {
			state.restartSoon()
		}
	} else {
		state.reloadDB(was, false)
	}
	return op, nil
}

func (state *controlState) reloadDB(was store.NetworkSettings, restart bool) {
	state.applySelf()
	state.syncSessions()
	state.reloadResolver()
	if settings, err := state.data().NetworkSettings(); err == nil {
		state.node.Retune(tunablesFrom(settings))
		if restart && store.RestartFields(was, settings) != "" {
			state.restartSoon()
		}
	}
}
