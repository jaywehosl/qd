package panel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

func (a *API) Converge(stop <-chan struct{}, open func() bool) {
	tick := time.NewTicker(convergeEvery)
	defer tick.Stop()

	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if open != nil && !open() {
				continue
			}
			a.evenOut()
		}
	}
}

func (f *Fleet) descends(source NodeHealth, base store.Stamp) bool {
	data, err := f.ask(source.NodeAddress, "db.ancestor", map[string]any{"base": base, "target": source.stamp()})
	var said struct{ Found bool }
	return err == nil && json.Unmarshal(data, &said) == nil && said.Found
}

func (f *Fleet) verifiedFrom(head, base store.Stamp) bool {
	local, verified := f.stamps()
	return local == base && verified == head && base.Digest != "" && base.Revision < head.Revision
}

func (f *Fleet) hasAncestor(health []NodeHealth, head, base store.Stamp) bool {
	if head.Revision <= base.Revision || head.Digest == "" || base.Digest == "" {
		return false
	}
	for _, h := range health {
		if !h.Online || h.Mismatch || h.Network != f.network || h.PendingUntil != 0 || h.stamp() != head {
			continue
		}
		if f.descends(h, base) {
			return true
		}
	}
	return false
}

func (a *API) followEdit(health []NodeHealth) {
	f := a.fleet
	base, head := f.stamps()
	if base.Digest == "" || head.Revision <= base.Revision || membershipError(health) != nil {
		return
	}
	var sources []NodeHealth
	for _, h := range health {
		if h.Mismatch || h.PendingUntil != 0 || h.RestoreSplit || h.Busy != "" {
			return
		}
		if !h.Online {
			if h.Digest != "" && h.Revision >= base.Revision && h.stamp() != base && h.stamp() != head {
				return
			}
			continue
		}
		if h.Network != f.network || h.stamp() != head {
			return
		}
		if h.Restore != nil && h.Restore.Revision == head.Revision && h.Restore.Digest == head.Digest {
			return
		}
		sources = append(sources, h)
	}
	a.rememberConsensus(sources)
}

func (a *API) evenOut() {
	if !a.transfer.TryLock() {
		return
	}
	defer a.transfer.Unlock()
	health := a.fleet.Health()
	if len(health) == 0 {
		return
	}
	if err := a.observeRestore(health); err != nil {
		fmt.Printf("fleet    restore status: %v\n", err)
		return
	}
	updated, err := a.observeEdits(health)
	if err != nil {
		fmt.Printf("fleet    edit status: %v\n", err)
		return
	}
	if updated || membershipError(health) != nil {
		return
	}
	best := health[0]
	for _, h := range health {
		if !h.Online {
			a.followEdit(health)
			return
		}
		if h.Mismatch || h.Busy != "" || h.PendingUntil > 0 || h.RestoreSplit || h.Digest == "" || h.Network != best.Network {
			return
		}
		if h.Revision > best.Revision {
			best = h
		}
	}
	if !a.fleet.trusted(best.stamp()) {
		return
	}
	var behind []NodeHealth
	proven := map[store.Stamp]bool{}
	for _, h := range health {
		if h.stamp() == best.stamp() {
			continue
		}
		if !proven[h.stamp()] && !a.fleet.hasAncestor(health, best.stamp(), h.stamp()) {
			return
		}
		proven[h.stamp()] = true
		behind = append(behind, h)
	}
	if len(behind) == 0 {
		a.rememberConsensus(health)
		return
	}
	if _, err := a.localBasis(); err != nil {
		return
	}
	for _, h := range behind {
		if err := a.syncOne(best, h); err != nil {
			fmt.Printf("fleet    %s: %v\n", h.Tag, err)
			return
		}
	}
}

func checkRecipient(next, before *store.Snapshot, target NodeHealth) error {
	expected, actual := next.Node(target.ID), before.Node(target.ID)
	if expected == nil || actual == nil || expected.UID != target.UID || expected.UUID == "" || actual.UUID != expected.UUID {
		return fault.WithSubject(fault.New(fault.WrongNode, "the installation does not match the selected node"), target.Tag)
	}
	if actual.UID != expected.UID && !target.Joining && !unjoined(before.Revision, before.State) {
		return fault.WithSubject(fault.New(fault.WrongNode, "the target belongs to another node record"), target.Tag)
	}
	if !strings.EqualFold(expected.Address, actual.Address) || expected.Port != actual.Port || expected.Role != actual.Role ||
		expected.NATSlot != actual.NATSlot || expected.TLSAuthority() != actual.TLSAuthority() {
		return fault.WithSubject(fault.New(fault.OtherNetwork, "the node parameters do not match the installation"), target.Tag)
	}
	return nil
}

func (a *API) syncOne(source, target NodeHealth) error {
	op := newUUID()
	device, err := a.deviceID()
	if err != nil {
		return err
	}
	release, err := a.fleet.reserve([]NodeHealth{source, target}, op, "sync")
	if err != nil {
		return err
	}
	defer release()
	blob, snap, err := a.verifiedBackup(source)
	if err != nil {
		return err
	}
	if n := snap.Node(target.ID); n == nil || n.UID != target.UID {
		return fault.WithSubject(fault.New(fault.WrongNode, "the source does not contain the selected node"), target.Tag)
	}
	if target.Mismatch {
		_, before, err := a.verifiedBackup(target)
		if err != nil {
			return err
		}
		if err = checkRecipient(snap, before, target); err != nil {
			return err
		}
	}
	sum := sumOf(blob)
	stamp := snap.Stamp()
	if err = a.stage(target, op, blob, sum, stamp); err != nil {
		return err
	}
	applied, err := a.apply(target, op, "sync", sum, stamp, device)
	if err != nil {
		return err
	}
	a.cache.forget()
	if applied.Restarting {
		ack := WriteResult{OK: true, Restarting: true, started: target.started, NodeID: target.ID, Tag: target.Tag, target: stamp}
		if ok, missing := a.fleet.Settled([]WriteResult{ack}, settleWait); !ok {
			return fault.WithSubject(fault.Errorf(fault.Restart, "configuration saved, restart unverified on %s", missing), missing)
		}
	}
	return nil
}

func (a *API) syncNetwork(w http.ResponseWriter, r *http.Request) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	var req struct {
		NodeID          int
		Source          int
		TargetUID       string
		SourceUID       string
		Check           string
		ReplaceDiverged bool
	}
	if err := bindBody(r, &req); err != nil || req.NodeID <= 0 {
		sendFail(w, fault.Errorf(fault.SyncSource, "select the receiving node"))
		return
	}
	health := a.fleet.Health()
	if err := membershipError(health); err != nil {
		sendFail(w, err)
		return
	}
	var source, target *NodeHealth
	for i, h := range health {
		if !h.Online || h.PendingUntil > 0 || h.Digest == "" {
			continue
		}
		if h.ID == req.NodeID {
			target = &health[i]
			continue
		}
		if h.Mismatch || req.Source != 0 && req.Source != h.ID {
			continue
		}
		if source == nil || h.Revision > source.Revision {
			source = &health[i]
		}
	}
	if target != nil && target.Joining && source == nil && req.Source == 0 {
		sendFail(w, fault.WithSubject(fault.New(fault.Joining, target.Error), target.Tag))
		return
	}
	if target == nil || source == nil || target.Network != source.Network || source.Network != a.fleet.network {
		sendFail(w, fault.Errorf(fault.SyncSource, "no available source and target in the same network"))
		return
	}
	if req.TargetUID != "" && target.UID != req.TargetUID || req.SourceUID != "" && source.UID != req.SourceUID {
		sendFail(w, fault.New(fault.Changed, "selected node identity changed"))
		return
	}
	if target.Busy != "" || source.Busy != "" {
		sendFail(w, fault.New(fault.Busy, "a selected node is busy"))
		return
	}
	if source.Revision <= target.Revision {
		sendFail(w, fault.Errorf(fault.SyncSource, "source needs a higher revision; for conflicting versions use backup and restore"))
		return
	}
	if req.Source == 0 {
		if target.RestoreSplit || source.RestoreSplit {
			sendFail(w, fault.New(fault.SyncSource, "restore outcomes differ, select the source explicitly"))
			return
		}
		for _, h := range health {
			if h.Online && h.Revision == source.Revision && h.stamp() != source.stamp() {
				sendFail(w, fault.Errorf(fault.SyncSource, "conflicting versions, select the source"))
				return
			}
		}
	}
	diverged := !target.Mismatch && source.Digest != target.Digest && !a.fleet.hasAncestor(health, source.stamp(), target.stamp())
	raw, _ := json.Marshal([]any{source.Network, source.UID, source.Address, source.Port, source.stamp(), source.RestoreSplit, target.UID, target.ObservedUID, target.Joining, target.Address, target.Port, target.stamp(), target.RestoreSplit, diverged})
	check := sumOf(raw)
	if req.Check == "" {
		_, next, err := a.verifiedBackup(*source)
		if err != nil {
			sendFail(w, err)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		_, before, err := a.verifiedBackup(*target)
		if err != nil {
			sendFail(w, err)
			return
		}
		if err = checkRecipient(next, before, *target); err != nil {
			sendFail(w, err)
			return
		}
		sendOK(w, map[string]any{"check": check, "source": source.Tag, "target": target.Tag, "from": target.Revision, "to": source.Revision, "sourceDigest": source.Digest, "targetDigest": target.Digest, "diff": before.Differences(next), "diverged": diverged})
		return
	}
	if check != req.Check || r.Context().Err() != nil {
		sendFail(w, fault.Errorf(fault.Preview, "configuration changed since preview"))
		return
	}
	if diverged && (!req.ReplaceDiverged || req.Source != source.ID || req.SourceUID != source.UID || req.TargetUID != target.UID) {
		sendFail(w, fault.WithSubject(fault.New(fault.Diverged, "replacement of a divergent configuration requires explicit confirmation"), target.Tag))
		return
	}
	if err := a.syncOne(*source, *target); err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, map[string]any{"source": source.ID, "revision": source.Revision})
}

const convergeEvery = 5 * time.Second
