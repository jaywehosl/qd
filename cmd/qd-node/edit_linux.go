package main

import (
	"encoding/json"

	"github.com/jaywehosl/qd/internal/store"
)

func (state *controlState) editConfig(req request) response {
	var edit store.Edit
	if err := json.Unmarshal(req.Body, &edit); err != nil {
		return rejected(err)
	}
	if edit.Action != req.Op {
		return response{Error: "unexpected edit action"}
	}
	if edit.RetireUID != "" {
		self, ok := state.selfRow()
		if !ok || self.UID != edit.RetireUID {
			return response{Error: "retirement belongs to another node"}
		}
	}
	db := state.data()
	was, err := db.NetworkSettings()
	if err != nil {
		return rejected(err)
	}
	next, err := db.ApplyEdit(edit, req.Auth)
	if err != nil {
		return rejected(err)
	}
	moved := ""
	switch req.Op {
	case "network.settings.save":
		state.reloadResolver()
		state.node.Retune(tunablesFrom(next.Settings))
		state.syncSessions()
		if moved = store.RestartFields(was, next.Settings); moved != "" {
			state.restartSoon()
		}
	case "nodes.save", "nodes.delete", "entrypoints.save", "entrypoints.delete":
		state.applySelf()
		state.syncSessions()
		if req.Op == "nodes.save" {
			state.followPort()
		}
	case "dns.records.save", "dns.records.delete":
		state.reloadResolver()
	default:
		state.syncSessions()
	}
	return reply(req, map[string]any{"stamp": next.Stamp(), "restarting": moved != "", "moved": moved, "retired": edit.RetireUID != ""})
}
