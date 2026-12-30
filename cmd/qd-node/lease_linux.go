package main

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

type writeLease struct {
	id, auth, mode, actor string
	until                 time.Time
}

func (l writeLease) active() bool {
	return l.id != "" && time.Now().Before(l.until)
}

func (state *controlState) reserve(req request) response {
	var b struct {
		ID, Mode string
		Base     store.Stamp
	}
	if err := json.Unmarshal(req.Body, &b); err != nil {
		return rejected(err)
	}
	id, err := uuid.Parse(b.ID)
	if err != nil || id == uuid.Nil || id.String() != b.ID {
		return response{Error: "invalid lease id"}
	}
	l := state.lease
	if req.Op == "db.release" {
		if l.id == b.ID && l.auth == req.Auth {
			state.lease = writeLease{}
			if state.upload != nil && state.upload.id == b.ID {
				state.dropUpload()
			}
		}
		return reply(req, map[string]bool{"released": true})
	}
	if b.Mode != "edit" && b.Mode != "sync" && b.Mode != "restore" {
		return response{Error: "invalid write mode"}
	}
	if l.active() && (l.id != b.ID || l.auth != req.Auth || l.mode != b.Mode) {
		return response{Code: fault.Busy, Error: "another panel is updating this node"}
	}
	db := state.data()
	if p, err := db.Pending(); err != nil {
		return rejected(err)
	} else if p != nil {
		return response{Code: fault.Awaiting, Error: "restore awaits confirmation"}
	}
	config, err := db.Snapshot()
	if err != nil {
		return rejected(err)
	}
	if config.Stamp() != b.Base {
		return response{Code: fault.Changed, Error: "configuration changed before reservation, refresh first"}
	}
	if b.Mode != "sync" && state.joining(&config.State) {
		return response{Code: fault.Joining, Error: "synchronize the new node before editing"}
	}
	actor := config.Admin(req.Auth)
	if actor == "" {
		return response{Code: fault.Access, Error: "administrator unavailable"}
	}
	for _, c := range config.Clients {
		if c.UID == actor {
			actor = c.Tag
			break
		}
	}
	state.lease = writeLease{id: b.ID, auth: req.Auth, mode: b.Mode, actor: actor, until: time.Now().Add(time.Minute)}
	return reply(req, map[string]string{"id": b.ID})
}

func (state *controlState) requireLease(auth, id, mode string) error {
	l := &state.lease
	if !l.active() || l.id != id || l.auth != auth || l.mode != mode {
		return fault.New(fault.Busy, "missing or expired write reservation")
	}
	l.until = time.Now().Add(time.Minute)
	return nil
}
