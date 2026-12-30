package panel

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
)

type restoreNode struct {
	NodeAddress
	Before       store.Stamp `json:"before"`
	Actual       store.Stamp `json:"actual"`
	Reason       string      `json:"reason,omitempty"`
	Finished     int64       `json:"finished,omitempty"`
	Started      int64       `json:"started,omitempty"`
	AwaitRestart bool        `json:"awaitRestart,omitempty"`
	State        string      `json:"state"`
	Deadline     int64       `json:"deadline,omitempty"`
	Error        string      `json:"error,omitempty"`
	Code         fault.Code  `json:"code,omitempty"`
}

type restoreReceipt struct {
	ID         string        `json:"id"`
	Actor      string        `json:"actor,omitempty"`
	Device     string        `json:"device,omitempty"`
	Staged     bool          `json:"staged,omitempty"`
	Skipped    []string      `json:"skipped,omitempty"`
	Ref        string        `json:"ref,omitempty"`
	At         int64         `json:"at,omitempty"`
	Target     store.Stamp   `json:"target"`
	Local      store.Stamp   `json:"local"`
	LocalError string        `json:"localError,omitempty"`
	LocalCode  fault.Code    `json:"localCode,omitempty"`
	Issues     []nodeIssue   `json:"issues,omitempty"`
	Nodes      []restoreNode `json:"nodes"`
	Missing    []string      `json:"missing,omitempty"`
}

func (a *API) lastRestore() (*restoreReceipt, error) {
	if a.archive == nil {
		return nil, nil
	}
	raw, err := a.archive.AdminState(a.fleet.scope(), "restore")
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var last restoreReceipt
	if err = json.Unmarshal(raw, &last); err != nil {
		return nil, err
	}
	return &last, nil
}

func (a *API) saveReceipt(receipt *restoreReceipt) error {
	if a.archive == nil {
		return fault.Errorf(fault.LocalCopy, "local operation journal unavailable")
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return a.archive.SaveAdminState(a.fleet.scope(), "restore", raw)
}

func (a *API) stageRestore(receipt, old *restoreReceipt, next *store.Snapshot) error {
	blob, err := a.configFile(next)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	changes := map[string][]byte{"restore": metadata, "restoring/" + receipt.ID: blob}
	if old != nil {
		previous := *old
		previous.Staged = false
		raw, err := json.Marshal(previous)
		if err != nil {
			return err
		}
		changes["restore/"+old.ID] = raw
		changes["restoring/"+old.ID] = nil
	}
	return a.archive.SaveAdminBatch(a.fleet.scope(), changes)
}

func parallel(count int, do func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := 0; i < count; i++ {
		slots <- struct{}{}
		wg.Add(1)
		go func() { defer func() { <-slots; wg.Done() }(); do(i) }()
	}
	wg.Wait()
}

func localDeadline(op store.Operation, requested time.Time) int64 {
	if op.State != store.Pending || op.ServerTime == 0 {
		return op.Deadline
	}
	return requested.UnixMilli() + max(0, op.Deadline-op.ServerTime)
}

func (a *API) updateReceipt(receipt *restoreReceipt, cmd string) error {
	parallel(len(receipt.Nodes), func(i int) {
		n := &receipt.Nodes[i]
		if n.State == store.Confirmed || n.State == store.Reverted || n.State == store.NotApplied {
			return
		}
		arg := map[string]string{"id": receipt.ID, "uid": n.UID, "network": a.fleet.network}
		requested := time.Now()
		body, err := a.fleet.ask(n.NodeAddress, cmd, arg)
		if err != nil && cmd != "db.status" {
			requested = time.Now()
			body, err = a.fleet.ask(n.NodeAddress, "db.status", arg)
		}
		n.Error, n.Code = "", ""
		var op store.Operation
		if err == nil {
			err = json.Unmarshal(body, &op)
		}
		if err != nil {
			n.State = "unknown"
			n.Error = err.Error()
			n.Code = adminCode(err, fault.NoReply)
			return
		}
		if !receipt.matches(n, op) {
			n.State = "unknown"
			n.Error = "invalid operation receipt"
			n.Code = fault.Receipt
			return
		}
		n.State, n.Deadline = op.State, localDeadline(op, requested)
		n.Actual, n.Reason, n.Finished = op.Stamp, op.Reason, op.Finished
		n.AwaitRestart = op.State == store.Confirmed && op.Restarting
	})
	return a.recordOutcome(receipt, nil)
}

func (r *restoreReceipt) matches(n *restoreNode, op store.Operation) bool {
	if op.ID != r.ID {
		return false
	}
	if op.State == store.NotApplied {
		return true
	}
	if r.Device != "" && op.Device != r.Device {
		return false
	}
	switch op.State {
	case store.Reverted:
		return op.Revision > r.Target.Revision && len(op.Digest) == 64 && (n.Before.Digest == "" || op.Digest == n.Before.Digest)
	case store.Pending, store.Confirmed:
		return op.Stamp == r.Target
	}
	return false
}

func (a *API) observeRestore(health []NodeHealth) error {
	last, err := a.lastRestore()
	if err != nil || last == nil {
		return err
	}
	lookup := map[string]NodeHealth{}
	for _, h := range health {
		if h.Online && !h.Mismatch && h.Network == a.fleet.network {
			lookup[h.UID] = h
		}
	}
	recheck := last.LocalError != ""
	for _, n := range last.Nodes {
		h, ok := lookup[n.UID]
		if !ok {
			continue
		}
		if n.AwaitRestart && n.Started != h.started {
			recheck = true
		}
		if (n.State == "unknown" || n.State == store.Pending) && (h.Restore == nil || h.Restore.Ref != last.Ref || h.Restore.State != n.State) {
			return a.updateReceipt(last, "db.status")
		}
	}
	if recheck {
		return a.recordOutcome(last, health)
	}
	return nil
}

func (a *API) recordOutcome(receipt *restoreReceipt, health []NodeHealth) error {
	for i := range receipt.Nodes {
		n := &receipt.Nodes[i]
		if !n.AwaitRestart {
			continue
		}
		if health == nil {
			health = a.fleet.Health()
		}
		for _, h := range health {
			if !h.Online || h.Mismatch || h.Network != a.fleet.network || h.UID != n.UID || h.PendingUntil != 0 || h.started == 0 || n.Started == 0 || h.started == n.Started {
				continue
			}
			if h.stamp() == receipt.Target || h.Revision > receipt.Target.Revision && a.fleet.descends(h, receipt.Target) {
				n.AwaitRestart = false
				break
			}
		}
	}
	receipt.LocalError, receipt.LocalCode = "", ""
	if err := a.finishRestore(receipt); err != nil {
		receipt.LocalError = err.Error()
		receipt.LocalCode = adminCode(err, fault.LocalCopy)
		return a.saveReceipt(receipt)
	}
	return nil
}

func (a *API) finishRestore(receipt *restoreReceipt) error {
	confirmed := len(receipt.Nodes) > 0
	for _, n := range receipt.Nodes {
		if n.State == store.Pending || n.State == "unknown" {
			return a.saveReceipt(receipt)
		}
		if n.State != store.Confirmed {
			confirmed = false
		}
	}
	scope := a.fleet.scope()
	key := "restoring/" + receipt.ID
	raw, err := a.archive.AdminState(scope, key)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		if receipt.Staged && confirmed {
			return fault.Errorf(fault.LocalCopy, "missing local copy for confirmed restore")
		}
		return a.saveReceipt(receipt)
	}
	changes := map[string][]byte{key: nil}
	var next *store.Snapshot
	if confirmed {
		var current store.Stamp
		data, e := a.archive.AdminState(scope, "config")
		if e != nil {
			return e
		}
		if len(data) > 0 {
			local, e := a.parseBackup(data)
			if e != nil {
				current.Digest = "invalid/" + sumOf(data)
				if current != receipt.Local {
					return e
				}
				changes["config.invalid"] = data
			} else {
				current = local.Stamp()
			}
		}
		if current == receipt.Local && current != receipt.Target {
			if next, err = a.verifiedConfig(receipt.Target, raw); err != nil {
				return err
			}
			changes["config"] = raw
		} else if current != receipt.Target && current.Revision <= receipt.Target.Revision {
			return fault.Errorf(fault.Changed, "local configuration changed during restore, compare copies before editing")
		}
	}
	saved := *receipt
	saved.Staged = false
	if changes["restore"], err = json.Marshal(saved); err != nil {
		return err
	}
	if err = a.archive.SaveAdminBatch(scope, changes); err != nil {
		return err
	}
	receipt.Staged = false
	if next != nil {
		a.useConfig(next)
	}
	return nil
}

func (a *API) restoreStatus(w http.ResponseWriter, r *http.Request) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	last, err := a.lastRestore()
	if err == nil && last != nil {
		err = a.updateReceipt(last, "db.status")
	}
	if err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, last)
}

func (a *API) restoreDecision(w http.ResponseWriter, r *http.Request) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	var b struct {
		ID     string
		Action string
	}
	if err := bindBody(r, &b); err != nil {
		sendFail(w, err)
		return
	}
	last, err := a.lastRestore()
	if err != nil || last == nil || last.ID != b.ID || (b.Action != "confirm" && b.Action != "rollback") {
		sendFail(w, fault.Errorf(fault.Receipt, "unknown restore or action"))
		return
	}
	if b.Action == "confirm" {
		if err = a.updateReceipt(last, "db.status"); err != nil {
			sendFail(w, err)
			return
		}
		now := time.Now().UnixMilli()
		for _, n := range last.Nodes {
			if n.State != store.Confirmed && (n.State != store.Pending || n.Deadline <= now) {
				sendOK(w, last)
				return
			}
		}
	}
	if err = a.updateReceipt(last, "db."+b.Action); err != nil {
		sendFail(w, err)
		return
	}
	a.cache.forget()
	sendOK(w, last)
}

func (a *API) backupStatus(w http.ResponseWriter, r *http.Request) {
	a.transfer.Lock()
	defer a.transfer.Unlock()
	health := a.fleet.readHealth()
	var local *store.Stamp
	_, s, err := a.cachedBackup()
	if err == nil {
		v := s.Stamp()
		local = &v
	}
	sendOK(w, map[string]any{"nodes": health, "local": local, "localInvalid": err != nil && err != errNoBackup})
}

func readUpload(r *http.Request) ([]byte, map[string]string, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, nil, err
	}
	var blob []byte
	fields := map[string]string{}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		name := part.FormName()
		switch name {
		case "db":
			if blob != nil {
				return nil, nil, fault.Errorf(fault.Backup, "more than one backup")
			}
			blob, err = io.ReadAll(io.LimitReader(part, store.MaxBackup+1))
			if err != nil || len(blob) < 512 || len(blob) > store.MaxBackup {
				return nil, nil, fault.Errorf(fault.Backup, "invalid backup size")
			}
		case "action", "check", "sum", "merge", "picks":
			limit := 128
			if name == "picks" {
				limit = 512 << 10
			}
			data, err := io.ReadAll(io.LimitReader(part, int64(limit+1)))
			if err != nil || len(data) == 0 || len(data) > limit || fields[name] != "" {
				return nil, nil, fault.Errorf(fault.Backup, "invalid upload metadata")
			}
			fields[name] = string(data)
		default:
			return nil, nil, fault.Errorf(fault.Backup, "unexpected upload field")
		}
	}
	if blob == nil || sumOf(blob) != fields["sum"] {
		return nil, nil, fault.Errorf(fault.Checksum, "backup checksum mismatch")
	}
	return blob, fields, nil
}

func (a *API) importDB(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, store.MaxBackup+(1<<20))
	blob, fields, err := readUpload(r)
	if err != nil {
		sendFail(w, fault.Fallback(err, fault.Backup))
		return
	}
	sum := fields["sum"]
	a.transfer.Lock()
	defer a.transfer.Unlock()
	s, err := a.parseBackup(blob)
	if err != nil {
		sendFail(w, err)
		return
	}
	var old *restoreReceipt
	if fields["action"] == "restore" {
		old, err = a.lastRestore()
		if err != nil {
			sendFail(w, err)
			return
		}
		if old != nil {
			if err = a.updateReceipt(old, "db.status"); err != nil {
				sendFail(w, err)
				return
			}
			for _, n := range old.Nodes {
				if n.State == store.Pending {
					sendFail(w, fault.WithSubject(fault.Errorf(fault.Awaiting, "resolve the earlier restore on %s first", n.Tag), n.Tag))
					return
				}
			}
		}
	}
	health := a.fleet.Health()
	if err := membershipError(health); err != nil {
		sendFail(w, err)
		return
	}
	if len(health) != len(s.Nodes) {
		sendFail(w, fault.Errorf(fault.OtherNetwork, "the set of nodes differs from the current network"))
		return
	}
	var targets []NodeHealth
	var missing []string
	var issues []nodeIssue
	var skipped []string
	type expected struct {
		ID     int
		UID    string
		Online bool
		Base   store.Stamp
		Code   fault.Code
	}
	seen := []expected{}
	revision := s.Revision
	for _, h := range health {
		n := s.Node(h.ID)
		if n == nil || n.UID != h.UID || !strings.EqualFold(n.Address, h.Address) || n.Port != h.Port {
			sendFail(w, fault.WithSubject(fault.Errorf(fault.OtherNetwork, "backup does not match %s (%s)", h.Tag, h.Address), h.Tag))
			return
		}
		revision = max(revision, h.Revision)
		seen = append(seen, expected{h.ID, h.UID, h.Online, h.stamp(), h.Code})
		if !h.Online {
			issues = append(issues, h.issue())
			missing = append(missing, h.Tag+" — "+h.Error)
			skipped = append(skipped, h.Tag)
			continue
		}
		if h.PendingUntil > 0 {
			sendFail(w, fault.WithSubject(fault.Errorf(fault.Awaiting, "%s is waiting for restore confirmation", h.Tag), h.Tag))
			return
		}
		if h.Mismatch || len(h.Digest) != 64 {
			sendFail(w, fault.WithSubject(fault.Errorf(fault.Identity, "cannot restore %s, verify its version, identity and pending operations", h.Tag), h.Tag))
			return
		}
		targets = append(targets, h)
	}
	if len(targets) == 0 {
		sendFail(w, fault.Errorf(fault.Offline, "no nodes answered"))
		return
	}
	data, local, localErr := a.cachedBackup()
	var localStamp store.Stamp
	if localErr == nil {
		localStamp = local.Stamp()
		revision = max(revision, local.Revision)
	} else if localErr != errNoBackup {
		if len(data) == 0 {
			sendFail(w, localErr)
			return
		}
		localStamp.Digest = "invalid/" + sumOf(data)
	}
	next := store.Stamp{Revision: revision + 1, Digest: s.Stamp().Digest}
	raw, _ := json.Marshal([]any{sum, seen, next, localStamp})
	check := sumOf(raw)
	canMerge := localErr == nil && localStamp.Digest != next.Digest && local.SameNodes(s) == nil && local.Admin(a.fleet.Token()) == s.Admin(a.fleet.Token())
	if fields["action"] == "choices" || fields["merge"] != "" || fields["picks"] != "" {
		if !canMerge {
			sendFail(w, &store.MergeConflict{Reason: "stale"})
			return
		}
		comparison, err := local.Compare(s)
		if err != nil {
			sendFail(w, err)
			return
		}
		options, err := json.Marshal([]any{check, comparison.Options})
		if err != nil {
			sendFail(w, err)
			return
		}
		token := sumOf(options)
		if fields["action"] == "choices" {
			if fields["check"] != check || fields["merge"] != "" || fields["picks"] != "" {
				sendFail(w, &store.MergeConflict{Reason: "stale"})
				return
			}
			sendOK(w, map[string]any{"options": comparison.Options, "merge": token, "local": localStamp.Revision, "source": s.Revision})
			return
		}
		if fields["merge"] != token {
			sendFail(w, &store.MergeConflict{Reason: "stale"})
			return
		}
		var picks []int
		if json.Unmarshal([]byte(fields["picks"]), &picks) != nil || len(picks) == 0 {
			sendFail(w, &store.MergeConflict{Reason: "selection"})
			return
		}
		canonical, _ := json.Marshal(picks)
		if string(canonical) != fields["picks"] {
			sendFail(w, &store.MergeConflict{Reason: "selection"})
			return
		}
		s, err = comparison.Combine(picks, a.fleet.Token())
		if err != nil {
			sendFail(w, err)
			return
		}
		blob, err = a.configFile(s)
		if err != nil {
			sendFail(w, err)
			return
		}
		next.Digest = s.Stamp().Digest
		sum = sumOf(blob)
		raw, _ = json.Marshal([]any{token, picks, next})
		check = sumOf(raw)
		canMerge = false
	}
	if fields["action"] == "preview" {
		names := []string{}
		type summary struct {
			Nodes []string           `json:"nodes"`
			Diff  []store.Difference `json:"diff"`
			Local bool               `json:"local,omitempty"`
		}
		var details []summary
		index := map[string]int{}
		for _, h := range targets {
			names = append(names, h.Tag)
			if i, ok := index[h.Digest]; ok {
				details[i].Nodes = append(details[i].Nodes, h.Tag)
				continue
			}
			_, existing, err := a.verifiedBackup(h)
			if err != nil {
				sendFail(w, err)
				return
			}
			if err = existing.SameNodes(s); err != nil {
				sendFail(w, err)
				return
			}
			index[h.Digest] = len(details)
			details = append(details, summary{Nodes: []string{h.Tag}, Diff: existing.Differences(s)})
		}
		if localErr == nil {
			if i, ok := index[localStamp.Digest]; ok {
				details[i].Local = true
			} else if localStamp.Digest != next.Digest {
				details = append(details, summary{Local: true, Diff: local.Differences(s)})
			}
		}
		sendOK(w, map[string]any{"check": check, "clients": len(s.Clients), "groups": len(s.Groups), "nodes": names, "missing": missing, "issues": issues, "before": s.Revision, "after": next.Revision, "details": details, "localInvalid": localErr != nil && localErr != errNoBackup, "canMerge": canMerge})
		return
	}
	if fields["action"] != "restore" || fields["check"] != check {
		sendFail(w, fault.Errorf(fault.Preview, "network or file changed since preview, select the backup again"))
		return
	}
	operation := newUUID()
	device, err := a.deviceID()
	if err != nil {
		sendFail(w, err)
		return
	}
	release, err := a.fleet.reserve(targets, operation, "restore")
	if err != nil {
		sendFail(w, err)
		return
	}
	defer release()
	errors := make([]error, len(targets))
	parallel(len(targets), func(i int) { errors[i] = a.stage(targets[i], operation, blob, sum, s.Stamp()) })
	receipt := &restoreReceipt{ID: operation, Ref: store.OperationRef(operation), Actor: a.fleet.Tag(), Device: device, Staged: true, At: time.Now().UnixMilli(), Target: next, Local: localStamp, Missing: missing, Issues: issues, Skipped: skipped}
	for i, h := range targets {
		if errors[i] != nil {
			sendFail(w, fault.WithSubject(fault.Errorf(adminCode(errors[i], fault.NoReply), "%s: %w", h.Tag, errors[i]), h.Tag))
			return
		}
		receipt.Nodes = append(receipt.Nodes, restoreNode{NodeAddress: h.NodeAddress, Started: h.started, Before: h.stamp(), State: "unknown"})
	}
	if r.Context().Err() != nil {
		return
	}
	localNext := *s
	localNext.Revision = next.Revision
	err = a.stageRestore(receipt, old, &localNext)
	if err != nil {
		sendFail(w, err)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	parallel(len(targets), func(i int) {
		op, e := a.apply(targets[i], operation, "restore", sum, next, device)
		errors[i] = e
		if e == nil {
			receipt.Nodes[i].State = op.State
			receipt.Nodes[i].Deadline = op.Deadline
		} else {
			receipt.Nodes[i].Error = e.Error()
			receipt.Nodes[i].Code = adminCode(e, fault.Unconfirmed)
		}
	})
	a.cache.forget()
	for _, e := range errors {
		if e != nil {
			if err = a.updateReceipt(receipt, "db.rollback"); err != nil {
				sendFail(w, err)
				return
			}
			sendOK(w, receipt)
			return
		}
	}
	if err = a.saveReceipt(receipt); err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, receipt)
}

func (a *API) rememberConsensus(health []NodeHealth) {
	if len(health) == 0 || a.archive == nil {
		return
	}
	for _, h := range health {
		if !h.Online || h.Mismatch || h.PendingUntil > 0 || h.Digest == "" || h.stamp() != health[0].stamp() {
			return
		}
	}
	if a.saved == health[0].stamp() {
		return
	}
	if _, s, err := a.cachedBackup(); err != nil && err != errNoBackup {
		return
	} else if err == nil && s.Stamp() != health[0].stamp() {
		if s.Revision >= health[0].Revision {
			return
		}
		base, head := s.Stamp(), health[0].stamp()
		if base.Digest != head.Digest && !a.fleet.verifiedFrom(head, base) && !a.fleet.hasAncestor(health, head, base) {
			return
		}
	}
	if blob, s, err := a.verifiedBackup(health[0]); err == nil && !unjoined(s.Revision, s.State) {
		if err = a.archive.SaveAdminState(a.fleet.scope(), "config", blob); err != nil {
			fmt.Printf("fleet    saving configuration: %v\n", err)
			return
		}
		a.saved = s.Stamp()
		a.fleet.localConfig(s)
		a.cache.forget()
	}
}
