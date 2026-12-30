package panel

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qwire"
	"github.com/jaywehosl/qd/internal/store"
	"golang.org/x/sync/singleflight"
)

type NodeAddress struct {
	EditBase string `json:"editBase,omitempty"`
	UID      string `json:"uid,omitempty"`
	ID       int    `json:"id"`
	Tag      string `json:"tag"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Role     string `json:"role"`
	Enable   bool   `json:"enable"`

	DNSPrimary   string `json:"dnsPrimary"`
	DNSSecondary string `json:"dnsSecondary"`

	Authority string `json:"authority"`
	CertPath  string `json:"certPath"`
	KeyPath   string `json:"keyPath"`

	NATSlot int `json:"natSlot"`
}

type NodeHealth struct {
	denied            bool
	MembershipPending bool `json:"membershipPending,omitempty"`
	started           int64
	Restore           *store.RestoreResult `json:"restore,omitempty"`
	RestoreSplit      bool                 `json:"restoreSplit,omitempty"`
	Change            *store.Change        `json:"change,omitempty"`
	Busy              string               `json:"busy,omitempty"`
	Actor             string               `json:"actor,omitempty"`
	Digest            string               `json:"digest,omitempty"`
	Network           string               `json:"network,omitempty"`
	Mismatch          bool                 `json:"mismatch,omitempty"`
	Joining           bool                 `json:"joining,omitempty"`
	ObservedUID       string               `json:"observedUID,omitempty"`
	PendingUntil      int64                `json:"pendingUntil,omitempty"`
	NodeAddress
	Online    bool       `json:"online"`
	Status    string     `json:"status"`
	LatencyMs int        `json:"latencyMs"`
	Revision  int        `json:"revision"`
	Applied   int        `json:"appliedRevision"`
	UptimeSec int64      `json:"uptimeSecs"`
	Version   string     `json:"version"`
	Heartbeat int64      `json:"lastHeartbeat"`
	CPUPct    float64    `json:"cpuPct"`
	MemPct    float64    `json:"memPct"`
	Error     string     `json:"lastError,omitempty"`
	Code      fault.Code `json:"code,omitempty"`
}

type Fleet struct {
	onDenied func(int)
	readers  singleflight.Group
	probes   sync.Mutex
	stop     <-chan struct{}
	created  int64
	archive  adminArchive
	network  string
	key      qdcrypt.Key
	token    string
	tag      string
	wire     *qwire.Dialer

	outcomes      map[string]restoreOutcome
	outcomesDirty bool

	mu             sync.RWMutex
	config         *store.Snapshot
	localStamp     store.Stamp
	verified       store.Stamp
	waitingForSync bool
	nodes          map[int]NodeAddress
	seen           map[int]NodeHealth
}

func NewFleet(key qdcrypt.Key, wire *qwire.Dialer) *Fleet {
	return &Fleet{
		key:     key,
		network: (&store.Snapshot{Key: hex.EncodeToString(key[:])}).NetworkID(),
		wire:    wire,
		nodes:   map[int]NodeAddress{},
		seen:    map[int]NodeHealth{},
	}
}

func (f *Fleet) Token() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.token
}

func (f *Fleet) SetToken(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token == token {
		return
	}
	f.token = token
}

func (f *Fleet) Tag() string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.tag
}

func (f *Fleet) SetTag(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tag = tag
}

func (f *Fleet) Add(addr NodeAddress) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[addr.ID] = addr
}

func (f *Fleet) hasNodes() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.nodes) > 0
}

func (f *Fleet) Nodes() []NodeAddress {
	f.mu.RLock()
	defer f.mu.RUnlock()

	out := make([]NodeAddress, 0, len(f.nodes))
	for _, n := range f.nodes {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (f *Fleet) ask(addr NodeAddress, op string, body any) (json.RawMessage, error) {
	select {
	case <-f.stop:
		return nil, fault.Errorf(fault.Access, "admin session ended")
	default:
	}
	if f.wire == nil {
		return nil, fault.WithSubject(fault.Errorf(fault.NoReply, "no way to reach %s", addr.Tag), addr.Tag)
	}
	return f.wire.Raw(net.JoinHostPort(addr.Address, strconv.Itoa(addr.Port)), op, f.Token(), body)
}

func (f *Fleet) nodeList(addr NodeAddress, stamp store.Stamp) []NodeAddress {
	body, err := f.ask(addr, "nodes.list", nil)
	var rows []NodeAddress
	if err != nil || json.Unmarshal(body, &rows) != nil {
		return nil
	}
	base := stamp.EditBase()
	for _, row := range rows {
		if row.EditBase != base {
			return nil
		}
	}
	return rows
}

func unjoined(revision int, state netstate.State) bool {
	return revision == 0 && len(state.Nodes) == 1 && len(state.Groups) == 0 &&
		len(state.Clients) == 1 && state.Clients[0].Admin && state.Clients[0].GroupID == 0
}

func (f *Fleet) discoverSeeds(seeds []NodeAddress) bool {
	type candidate struct {
		rows     []NodeAddress
		stamp    store.Stamp
		contact  int
		unjoined bool
	}
	f.mu.RLock()
	local := f.localStamp
	f.mu.RUnlock()
	results := make(chan candidate, len(seeds))
	done := make(chan struct{})
	defer close(done)
	go parallel(len(seeds), func(i int) {
		select {
		case <-done:
			return
		default:
		}
		seed := seeds[i]
		var answer candidate
		defer func() { results <- answer }()
		body, err := f.ask(seed, "hello", nil)
		var info struct {
			ID           int
			UID, Network string
			Joining      bool
			PendingUntil int64
			store.Stamp
		}
		if err != nil || json.Unmarshal(body, &info) != nil || info.ID <= 0 || info.Revision < 0 || info.Network != f.network || info.UID == "" || info.Digest == "" {
			return
		}
		if info.Joining {
			answer.unjoined = true
			return
		}
		list := f.nodeList(seed, info.Stamp)
		for _, n := range list {
			if n.ID == info.ID && n.UID == info.UID && n.Port == seed.Port && strings.EqualFold(n.Address, seed.Address) {
				if info.PendingUntil > 0 {
					list = []NodeAddress{n}
				} else if info.Revision == 0 && len(list) == 1 && local.Digest == "" {
					data, err := f.ask(seed, "panel.view", map[string]store.Stamp{"expected": info.Stamp})
					var view store.PanelView
					if err != nil || json.Unmarshal(data, &view) != nil || view.EditBase != info.Stamp.EditBase() ||
						len(view.Nodes) != 1 || view.Nodes[0].UID != n.UID || len(view.Clients) == 0 {
						return
					}
					if unjoined(info.Revision, view.State) {
						answer.unjoined = true
						return
					}
				} else if local.Digest != "" && info.Revision > local.Revision {
					source := NodeHealth{NodeAddress: n, Digest: info.Digest, Revision: info.Revision}
					if local.Digest != info.Digest && !f.descends(source, local) {
						return
					}
					answer.contact = n.ID
				}
				answer.rows, answer.stamp = list, info.Stamp
				return
			}
		}
	})
	timer := time.NewTimer(healthWait)
	defer timer.Stop()
	var choices []candidate
	waiting := false
collect:
	for range seeds {
		select {
		case c := <-results:
			waiting = waiting || c.unjoined
			if len(c.rows) > 0 {
				choices = append(choices, c)
			}
		case <-timer.C:
			break collect
		}
	}
	f.mu.Lock()
	f.waitingForSync = waiting && len(choices) == 0 && len(f.nodes) == 0
	f.mu.Unlock()
	if len(choices) == 0 {
		return waiting
	}
	sort.SliceStable(choices, func(i, j int) bool {
		a, b := choices[i], choices[j]
		if a.stamp.Revision != b.stamp.Revision {
			return a.stamp.Revision > b.stamp.Revision
		}
		if len(a.rows) != len(b.rows) {
			return len(a.rows) > len(b.rows)
		}
		return a.stamp.Digest < b.stamp.Digest
	})
	f.probes.Lock()
	defer f.probes.Unlock()
	f.mu.RLock()
	unchanged := f.localStamp == local
	f.mu.RUnlock()
	if !unchanged {
		return true
	}
	head := choices[0].stamp
	conflict := slices.ContainsFunc(choices, func(c candidate) bool {
		return c.stamp.Revision == head.Revision && c.stamp.Digest != head.Digest
	})
	known := map[int]bool{}
	for _, n := range f.Nodes() {
		known[n.ID] = true
	}
	var add []NodeAddress
	for _, c := range choices {
		if local.Digest != "" && c.stamp != local && (c.contact == 0 || c.stamp != head || conflict) {
			continue
		}
		for _, n := range c.rows {
			if known[n.ID] && c.contact != n.ID {
				continue
			}
			known[n.ID] = true
			add = append(add, n)
		}
	}
	f.merge(add)
	return true
}

func (f *Fleet) Live() []NodeAddress {
	nodes := f.Nodes()
	out := make([]NodeAddress, 0, len(nodes))
	for _, n := range nodes {
		if f.answeredLately(n.ID) {
			out = append(out, n)
		}
	}
	return out
}

func (f *Fleet) answeredLately(id int) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	seen, known := f.seen[id]
	if !known || !seen.Online || seen.Heartbeat <= 0 {
		return false
	}
	return time.Since(time.Unix(seen.Heartbeat, 0)) < liveWindow
}

const liveWindow = 90 * time.Second

func (f *Fleet) Read(op string, body any) (json.RawMessage, error) {
	nodes := f.Live()
	if len(nodes) == 0 {
		f.mu.RLock()
		cold := f.config == nil && len(f.nodes) > 0
		f.mu.RUnlock()
		if cold {
			f.readHealth()
			nodes = f.Live()
		}
	}
	f.mu.RLock()
	var preferred []NodeAddress
	var digest string
	conflict := false
	local, stamp, verified := f.config, f.localStamp, f.verified
	waiting := f.waitingForSync && len(f.nodes) == 0
	top := -1
	for _, n := range nodes {
		h := f.seen[n.ID]
		if !h.Online || h.Mismatch || h.PendingUntil > 0 || h.Digest == "" || h.Network != f.network || h.UID != n.UID {
			continue
		}
		if h.RestoreSplit {
			conflict = true
			break
		}
		if h.Revision > top {
			top = h.Revision
			digest = h.Digest
			preferred = preferred[:0]
			conflict = false
		}
		if h.Revision == top && h.Digest != digest {
			conflict = true
		} else if h.Revision == top {
			preferred = append(preferred, n)
		}
	}
	f.mu.RUnlock()
	if body == nil && local != nil && (conflict || top <= stamp.Revision || verified.Revision != top || verified.Digest != digest) {
		switch op {
		case "panel.view", "nodes.list", "groups.list", "clients.list", "entrypoints.list", "dns.records", "network.settings":
			return json.Marshal(local.Rows(op, stamp))
		}
	}
	if conflict {
		return nil, fault.New(fault.Diverged, "nodes disagree, select a source in Backup")
	}
	if len(preferred) == 0 {
		if waiting {
			return nil, fault.New(fault.Joining, "only a node awaiting its initial synchronization answered")
		}
		return nil, fault.Errorf(fault.Offline, "no consistent node to read from")
	}
	if body == nil {
		body = map[string]store.Stamp{"expected": {Revision: top, Digest: digest}}
	}
	type reply struct {
		body json.RawMessage
		err  error
	}
	answers := make(chan reply, len(preferred))
	for _, n := range preferred {
		go func(n NodeAddress) {
			b, err := f.ask(n, op, body)
			answers <- reply{b, err}
		}(n)
	}
	var last error
	for range preferred {
		got := <-answers
		if got.err == nil {
			return got.body, nil
		}
		last = got.err
	}
	return nil, last
}

func (f *Fleet) TagOf(id int) string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.nodes[id].Tag
}

func (f *Fleet) Gather(op string, body any) map[int]json.RawMessage {
	live := f.Live()
	if len(live) == 0 {
		live = f.Nodes()
	}
	return f.gather(live, op, body)
}

func (f *Fleet) gatherStats(op string) map[int]json.RawMessage {
	live := f.Live()
	f.mu.RLock()
	live = slices.DeleteFunc(live, func(n NodeAddress) bool {
		h := f.seen[n.ID]
		return !h.Online || h.Mismatch || h.PendingUntil > 0 || f.nodes[n.ID] != n
	})
	f.mu.RUnlock()
	return f.gather(live, op, nil)
}

func (f *Fleet) gather(live []NodeAddress, op string, body any) map[int]json.RawMessage {
	out := make(map[int]json.RawMessage, len(live))
	if len(live) == 0 {
		return out
	}

	type got struct {
		id   int
		body json.RawMessage
	}
	answers := make(chan got, len(live))
	for _, n := range live {
		go func(n NodeAddress) {
			answer, err := f.ask(n, op, body)
			if err != nil {
				answers <- got{id: n.ID}
				return
			}
			answers <- got{id: n.ID, body: answer}
		}(n)
	}

	deadline := time.After(gatherWait)
	for range live {
		select {
		case g := <-answers:
			if g.body != nil {
				out[g.id] = g.body
			}
		case <-deadline:
			return out
		}
	}
	return out
}

const gatherWait = 5 * time.Second

func (f *Fleet) Ask(id int, op string, body any) (json.RawMessage, error) {
	f.mu.RLock()
	node, known := f.nodes[id]
	f.mu.RUnlock()
	if !known {
		return nil, fmt.Errorf("no node %d", id)
	}
	return f.ask(node, op, body)
}

type WriteResult struct {
	Unknown    bool `json:"unknown,omitempty"`
	started    int64
	target     store.Stamp
	NodeID     int        `json:"nodeId"`
	Tag        string     `json:"tag"`
	OK         bool       `json:"ok"`
	Skipped    bool       `json:"skipped,omitempty"`
	Error      string     `json:"error,omitempty"`
	Code       fault.Code `json:"code,omitempty"`
	Restarting bool       `json:"restarting,omitempty"`
	Moved      string     `json:"moved,omitempty"`
}

type editConflict struct {
	Revision int           `json:"revision"`
	Change   *store.Change `json:"change,omitempty"`
}

func (e *editConflict) Error() string {
	return fmt.Sprintf("configuration changed while editing, review revision %d", e.Revision)
}

type nodeIssue struct {
	Name string     `json:"name"`
	Code fault.Code `json:"code"`
}

func (h NodeHealth) issue() nodeIssue {
	code := h.Code
	if !code.Admin() {
		code = fault.NoReply
	}
	return nodeIssue{fmt.Sprintf("%s (%s)", h.Tag, h.Address), code}
}

type partialError struct {
	Missing []string    `json:"missing"`
	Issues  []nodeIssue `json:"issues,omitempty"`
	Code    string      `json:"code"`
}

func (p *partialError) Error() string { return "unreachable nodes: " + strings.Join(p.Missing, ", ") }

func (a *API) checkPartial(health []NodeHealth, op string, body any, skip int, decision string) error {
	nonce := a.partialNonce
	a.partialNonce = ""
	p := &partialError{}
	type site struct {
		ID           int
		UID, Address string
		Port         int
		Stamp        store.Stamp
		Online       bool
		Code         fault.Code
	}
	nodes := []site{}
	for _, h := range health {
		nodes = append(nodes, site{h.ID, h.UID, h.Address, h.Port, h.stamp(), h.Online, h.Code})
		if !h.Online {
			p.Issues = append(p.Issues, h.issue())
			p.Missing = append(p.Missing, fmt.Sprintf("%s (%s) — %s", h.Tag, h.Address, h.Error))
		}
	}
	if len(p.Missing) == len(health) {
		if len(health) == 1 && health[0].Code.Admin() {
			return fault.WithSubject(fault.New(health[0].Code, p.Missing[0]), health[0].Tag)
		}
		return fault.Errorf(fault.Offline, "no nodes answered: %s", strings.Join(p.Missing, ", "))
	}
	if len(p.Missing) == 0 && decision == "" {
		return nil
	}
	if decision == "" {
		nonce = newUUID()
		if nonce == "" {
			return fault.New(fault.Admin, "cannot create partial write confirmation")
		}
	}
	raw, err := json.Marshal([]any{nonce, op, body, skip, nodes})
	if err != nil {
		return err
	}
	p.Code = sumOf(raw)
	if decision != "" {
		if nonce == "" || len(p.Missing) == 0 || p.Code != decision {
			return fault.New(fault.Changed, "the request or node status changed since partial approval")
		}
		return nil
	}
	a.partialNonce = nonce
	return p
}

func (f *Fleet) checkWriters(health []NodeHealth, op string, skip int) error {
	if err := membershipError(health); err != nil {
		return err
	}
	partial := false
	for _, h := range health {
		if !h.Online {
			partial = true
			continue
		}
		if h.Mismatch && h.ID != skip {
			return fault.WithSubject(fault.New(h.Code, h.Error), h.Tag)
		}
		if h.PendingUntil != 0 {
			return fault.WithSubject(fault.Errorf(fault.Awaiting, "%s is waiting for restore confirmation", h.Tag), h.Tag)
		}
		if h.Busy != "" {
			return fault.WithSubject(fault.New(fault.Busy, "another panel is updating this node"), h.Tag)
		}
	}
	if !partial || netstate.Maintenance(op) {
		return nil
	}
	known, verified := f.stamps()
	if verified.Revision > known.Revision && known.Digest != "" {
		known = verified
	}
	for _, h := range health {
		if h.RestoreSplit {
			return fault.WithSubject(fault.New(fault.Diverged, "restore outcomes differ"), h.Tag)
		}
		if h.Online && h.ID != skip && known.Digest != "" && h.Revision <= known.Revision && h.stamp() != known {
			return fault.WithSubject(fault.New(fault.Diverged, "available node differs from the last verified configuration"), h.Tag)
		}
	}
	return nil
}

func (a *API) distribute(op string, body any, skip int, decision string) ([]WriteResult, error) {
	f := a.fleet
	health := f.Health()
	if err := f.checkWriters(health, op, skip); err != nil {
		a.partialNonce = ""
		return nil, err
	}
	if err := a.checkPartial(health, op, body, skip, decision); err != nil {
		return nil, err
	}
	var targets []NodeHealth
	var retiring *NodeHealth
	var base store.Stamp
	for i, h := range health {
		if !h.Online || h.Mismatch {
			continue
		}
		if len(h.Digest) != 64 {
			return nil, fault.WithSubject(fault.Errorf(fault.Identity, "verify identity and software on %s before writing", h.Tag), h.Tag)
		}
		if h.ID == skip {
			retiring = &health[i]
			continue
		}
		if len(targets) > 0 && h.stamp() != base {
			return nil, fault.WithSubject(fault.Errorf(fault.Diverged, "configuration differs between %s and %s; synchronize first", targets[0].Tag, h.Tag), targets[0].Tag+", "+h.Tag)
		}
		base = h.stamp()
		targets = append(targets, h)
	}
	if len(targets) == 0 {
		return nil, fault.Errorf(fault.Offline, "no node to write to")
	}
	if retiring != nil && retiring.stamp() != base {
		return nil, fault.WithSubject(fault.New(fault.Diverged, "compare the node's configuration before removing it"), retiring.Tag)
	}
	fields := map[string]any{}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
	}
	if fields == nil {
		return nil, fmt.Errorf("empty write")
	}
	expected := textOf(fields["editBase"])
	targeted := numberOf(fields["id"]) != 0 || numberOf(fields["clientId"]) != 0
	needsBase := targeted || op == "groups.members" || op == "clients.save" || op == "groups.save"
	missing := targeted && textOf(fields["uid"]) == "" || needsBase && expected == ""
	if missing || expected != "" && expected != base.EditBase() {
		return nil, &editConflict{Revision: base.Revision, Change: targets[0].Change}
	}
	delete(fields, "editBase")
	id := newUUID()
	participants := targets
	if retiring != nil {
		participants = append(participants, *retiring)
	}
	release, err := f.reserve(participants, id, "edit")
	if err != nil {
		return nil, err
	}
	defer release()
	if strings.HasSuffix(op, ".save") && numberOf(fields["id"]) == 0 && op != "network.settings.save" {
		fields["uid"] = newUUID()
		if (op == "nodes.save" || op == "clients.save") && textOf(fields["uuid"]) == "" {
			fields["uuid"] = newUUID()
		}
	}
	var payload any
	var edit store.Edit
	var draft *store.Snapshot
	var log []editReceipt
	if !netstate.Maintenance(op) {
		edit, draft, err = a.prepare(targets[0], op, id, fields, false)
		if err != nil {
			return nil, err
		}
		if edit.Target != edit.Base {
			log, err = a.beginEdit(edit, draft, health, skip)
			if err != nil {
				return nil, err
			}
		}
		payload = edit
	} else {
		fields["lease"] = id
		fields["base"] = base
		payload = fields
	}
	results := make([]WriteResult, len(targets))
	var wg sync.WaitGroup
	for i, n := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			one := WriteResult{NodeID: n.ID, Tag: n.Tag, started: n.started, target: edit.Target}
			if op == "restart" {
				one.target = base
			}
			data, err := f.ask(n.NodeAddress, op, payload)
			if err != nil {
				one.Error = err.Error()
				one.Code = adminCode(err, fault.NoReply)
			} else {
				var status struct {
					Stamp      store.Stamp
					Restarting bool   `json:"restarting"`
					Moved      string `json:"moved"`
				}
				if err = json.Unmarshal(data, &status); err != nil {
					one.Error = err.Error()
					one.Code = fault.Receipt
				} else if draft != nil && status.Stamp != edit.Target {
					one.Error = "unexpected configuration after change"
					one.Code = fault.Diverged
				} else {
					one.OK, one.Restarting, one.Moved = true, status.Restarting || op == "restart", status.Moved
				}
			}
			if !one.OK && len(log) > 0 {
				switch f.editStatus(n.NodeAddress, &log[0]) {
				case store.Confirmed:
					one.OK, one.Error, one.Code = true, "", ""
				case "unknown":
					one.Unknown = true
					one.Code = fault.Unconfirmed
				}
			}
			if one.OK && edit.RestartFields != "" {
				one.Restarting, one.Moved = true, edit.RestartFields
			}
			results[i] = one
		}()
	}
	wg.Wait()
	var retireErr error
	if len(log) > 0 {
		if removed := log[0].Removed; removed != nil {
			if slices.ContainsFunc(results, func(w WriteResult) bool { return !w.OK }) {
				removed.State = store.NotApplied
			} else if retiring == nil || retiring.ID != removed.ID || retiring.UID != removed.UID {
				removed.State = store.NotApplied
				retireErr = fault.WithSubject(fault.New(fault.Retired, "removed node unavailable or identity not verified"), removed.Tag)
			} else if e := a.disableReservedNode(*retiring, id); e != nil {
				retireErr = fault.WithSubject(fault.Errorf(fault.Retired, "removed %s but could not verify shutdown: %w", removed.Tag, e), removed.Tag)
			} else {
				removed.State = store.Confirmed
			}
		}
		if err := a.finishEdit(log, results); err != nil {
			return results, fault.Errorf(fault.LocalCopy, "could not save the edit outcome on this device: %w", err)
		}
	}
	for _, h := range health {
		if h.ID != skip && !h.Online {
			results = append(results, WriteResult{NodeID: h.ID, Tag: h.Tag, Skipped: true, Error: h.Error, Code: h.Code})
		}
	}
	var failures []string
	var code fault.Code
	var tags []string
	for _, one := range results {
		if !one.OK && !one.Skipped {
			if code == "" {
				code = one.Code
			} else if code != one.Code {
				code = fault.Admin
			}
			tags = append(tags, one.Tag)
			failures = append(failures, one.Tag+": "+one.Error)
		}
	}
	if len(failures) > 0 {
		return results, fault.WithSubject(fault.Errorf(code, "write failed on %s", strings.Join(failures, ", ")), strings.Join(tags, ", "))
	}
	return results, retireErr
}

func (f *Fleet) merge(rows []NodeAddress) bool {
	f.mu.Lock()
	changed := false
	for _, n := range rows {
		if n.Address == "" || n.Port < 1 || n.ID <= 0 {
			continue
		}
		old, known := f.nodes[n.ID]
		if known && old.UID != "" && n.UID != old.UID {
			continue
		}
		if old == n {
			continue
		}
		if old.Address != n.Address || old.Port != n.Port {
			delete(f.seen, n.ID)
		}
		f.nodes[n.ID] = n
		changed = true
	}
	f.mu.Unlock()
	if changed {
		f.rememberNodes()
	}
	return changed
}

func (f *Fleet) forgetRemoved(id int, uid string) {
	f.probes.Lock()
	defer f.probes.Unlock()
	f.mu.Lock()
	if f.nodes[id].UID == uid {
		delete(f.nodes, id)
		delete(f.seen, id)
	}
	f.mu.Unlock()
	f.rememberNodes()
}

func (h NodeHealth) stamp() store.Stamp { return store.Stamp{Revision: h.Revision, Digest: h.Digest} }

func (f *Fleet) stamps() (store.Stamp, store.Stamp) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.localStamp, f.verified
}

func (f *Fleet) trusted(remote store.Stamp) bool {
	local, verified := f.stamps()
	return local.Digest == "" || remote == local || remote == verified
}

func membershipError(health []NodeHealth) error {
	for _, h := range health {
		if h.MembershipPending {
			return fault.New(fault.Membership, "network membership has not been verified")
		}
		if h.Code == fault.Excluded {
			return fault.WithSubject(fault.New(fault.Excluded, "node has been removed from the network"), h.Tag)
		}
	}
	return nil
}

func (f *Fleet) reconcileNodes(best NodeHealth, local store.Stamp, rows []NodeAddress, disabled []NodeHealth) (bool, bool) {
	next := make(map[int]NodeAddress, len(rows))
	uids := make(map[string]bool, len(rows))
	for _, n := range rows {
		if n.ID <= 0 || n.UID == "" || n.Address == "" || n.Port < 1 || n.Port > 65535 || next[n.ID].UID != "" || uids[n.UID] {
			return false, false
		}
		next[n.ID] = n
		uids[n.UID] = true
	}
	if best.UID == "" || next[best.ID].UID != best.UID {
		return false, false
	}
	for _, h := range disabled {
		if next[h.ID].UID == h.UID {
			return false, false
		}
	}
	previous := f.Nodes()
	f.mu.RLock()
	config := f.config
	f.mu.RUnlock()
	var excluded []excludedSite
	proofs := map[store.Stamp]map[int][]string{}
	for _, n := range previous {
		if next[n.ID].UID == n.UID {
			continue
		}
		if n.UID == "" || uids[n.UID] {
			return false, false
		}
		base := local
		var saved *netstate.Node
		if config != nil {
			saved = config.Node(n.ID)
		}
		if saved == nil || saved.UID != n.UID {
			number, digest, ok := strings.Cut(n.EditBase, ".")
			revision, err := strconv.Atoi(number)
			if !ok || err != nil || revision < 0 || revision >= best.Revision || len(digest) != 64 {
				return false, false
			}
			base = store.Stamp{Revision: revision, Digest: digest}
		}
		removed, found := proofs[base]
		if !found {
			data, err := f.ask(best.NodeAddress, "db.removed", map[string]store.Stamp{"base": base, "target": best.stamp()})
			if err != nil || json.Unmarshal(data, &removed) != nil {
				return false, false
			}
			proofs[base] = removed
		}
		if !slices.Contains(removed[n.ID], n.UID) {
			return false, false
		}
		excluded = append(excluded, excludedSite{UID: n.UID, Tag: n.Tag, Address: n.Address, Revision: best.Revision})
	}
	var scope string
	if len(excluded) != 0 && f.archive != nil {
		scope = f.scope()
	}
	f.mu.Lock()
	if f.localStamp != local || len(f.nodes) != len(previous) {
		f.mu.Unlock()
		return false, false
	}
	for _, n := range previous {
		if f.nodes[n.ID] != n {
			f.mu.Unlock()
			return false, false
		}
	}
	if scope != "" {
		if err := f.recordExclusions(scope, rows, excluded); err != nil {
			f.mu.Unlock()
			return false, false
		}
	}
	changed := len(next) != len(previous)
	for _, old := range previous {
		n := next[old.ID]
		if old != n {
			changed = true
		}
		if old.UID != n.UID || old.Address != n.Address || old.Port != n.Port {
			delete(f.seen, old.ID)
		}
	}
	f.nodes = next
	if best.stamp() != local {
		f.verified = best.stamp()
	}
	f.mu.Unlock()
	if changed && len(excluded) == 0 {
		f.rememberNodes()
	}
	return changed, true
}

func (f *Fleet) staleNodes(health []NodeHealth, local store.Stamp) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.config == nil || f.localStamp != local {
		return false
	}
	base := local.EditBase()
	for _, h := range health {
		if h.EditBase == base {
			continue
		}
		if n := f.config.Node(h.ID); n == nil || n.UID != h.UID {
			return true
		}
	}
	return false
}

func (f *Fleet) readHealth() []NodeHealth {
	value, _, _ := f.readers.Do("health", func() (any, error) {
		return f.Health(), nil
	})
	return value.([]NodeHealth)
}

func (f *Fleet) Health() []NodeHealth {
	f.probes.Lock()
	defer f.probes.Unlock()
	health := f.probe()
	var best *NodeHealth
	for i := range health {
		h := &health[i]
		if h.RestoreSplit {
			return health
		}
		if !h.Online || h.Mismatch || h.PendingUntil > 0 {
			continue
		}
		if best == nil || h.Revision > best.Revision || h.Revision == best.Revision && h.Change != nil && h.Change.Action == "nodes.delete" {
			best = h
		}
	}
	f.mu.RLock()
	local := f.localStamp
	f.mu.RUnlock()
	if best != nil && (local.Digest == "" || best.Revision > local.Revision || best.stamp() == local && f.staleNodes(health, local)) {
		var disabled []NodeHealth
		for _, h := range health {
			if h.Online && !h.Mismatch && h.PendingUntil == 0 && h.Revision == best.Revision && h.Digest != best.Digest {
				if best.Change == nil || best.Change.Action != "nodes.delete" || best.Change.Ref == "" ||
					h.Change == nil || h.Change.Action != "nodes.save" || h.Change.Ref != best.Change.Ref {
					return health
				}
				disabled = append(disabled, h)
			}
		}
		if !f.trusted(best.stamp()) && local.Digest != best.Digest && !f.hasAncestor(health, best.stamp(), local) {
			return health
		}
		checked := map[store.Stamp]bool{local: true}
		for _, h := range health {
			if !h.Online || h.Mismatch || h.Revision >= best.Revision || h.Digest == best.Digest || checked[h.stamp()] {
				continue
			}
			if h.PendingUntil != 0 || !f.hasAncestor(health, best.stamp(), h.stamp()) {
				return health
			}
			checked[h.stamp()] = true
		}
		rows := f.nodeList(best.NodeAddress, best.stamp())
		changed, verified := f.reconcileNodes(*best, local, rows, disabled)
		if !verified {
			f.mu.Lock()
			f.verified = store.Stamp{}
			f.mu.Unlock()
			for i := range health {
				health[i].MembershipPending = true
			}
		} else if changed {
			return f.probe()
		}
	}
	return health
}

func (f *Fleet) inspect(n NodeAddress) (h NodeHealth) {
	h = NodeHealth{NodeAddress: n, Status: "offline"}
	started := time.Now()
	body, err := f.ask(n, "hello", nil)
	if err != nil {
		h.Error = err.Error()
		h.Code = adminCode(err, fault.NoReply)
		if h.Code == fault.Access && f.onDenied != nil {
			h.denied = true
			var status struct {
				Admin, Restoring bool
				Revision         int
			}
			data, checkErr := f.ask(n, "whoami", map[string]string{"token": f.Token()})
			if checkErr == nil && json.Unmarshal(data, &status) == nil {
				h.denied = !status.Admin && !status.Restoring
				h.Revision = status.Revision
			}
		}
		return
	}
	var info struct {
		Restore      *store.RestoreResult
		Change       *store.Change
		Busy, Actor  string
		Started      int64
		ID           int    `json:"id"`
		UID          string `json:"uid"`
		Joining      bool   `json:"joining"`
		Network      string `json:"network"`
		PendingUntil int64  `json:"pendingUntil"`
		store.Stamp
		UptimeSec int64   `json:"uptimeSecs"`
		CPUPct    float64 `json:"cpuPct"`
		MemPct    float64 `json:"memPct"`
		Version   string  `json:"version"`
	}
	if err := json.Unmarshal(body, &info); err != nil || info.ID != n.ID || info.Revision < 0 {
		h.Error = "invalid response or unexpected node id"
		h.Code = fault.Identity
		return
	}
	h.Joining = info.Joining && info.Network == f.network
	h.Mismatch = info.Joining || n.UID != "" && info.UID != n.UID || info.Network != "" && info.Network != f.network
	h.PendingUntil = info.PendingUntil
	h.Change = info.Change
	h.started = info.Started
	h.Restore = info.Restore
	h.Busy, h.Actor = info.Busy, info.Actor
	h.Digest, h.Network = info.Digest, info.Network
	h.Online, h.Status = true, "online"
	if h.Mismatch {
		h.ObservedUID = info.UID
		h.Error = "the node has a different identity"
		h.Code = fault.Identity
		h.Status = "conflict"
		if h.Joining {
			h.Error = "the node is awaiting its initial synchronization"
			h.Code = fault.Joining
			h.Status = "joining"
		}
	}
	h.LatencyMs = int(time.Since(started).Milliseconds())
	h.Revision, h.Applied = info.Revision, info.Revision
	h.UptimeSec, h.Version = info.UptimeSec, info.Version
	h.Heartbeat = time.Now().Unix()
	h.CPUPct, h.MemPct = info.CPUPct, info.MemPct
	return h
}

func (f *Fleet) markRestoreSplits(health []NodeHealth) {
	if len(health) == 0 {
		return
	}
	previous := f.restoreOutcomes()
	next := map[string]restoreOutcome{}
	byRef := map[string][]int{}
	for i, h := range health {
		if h.UID == "" {
			continue
		}
		outcome := previous[h.UID]
		if h.Online {
			r := h.Restore
			if h.Mismatch || h.PendingUntil > 0 || r == nil || r.Revision != h.Revision || r.Digest != h.Digest {
				continue
			}
			outcome = restoreOutcome{Ref: r.Ref, State: r.State}
		}
		if outcome.Ref == "" || outcome.State != store.Confirmed && outcome.State != store.Reverted {
			continue
		}
		next[h.UID] = outcome
		byRef[outcome.Ref] = append(byRef[outcome.Ref], i)
	}
	for _, indices := range byRef {
		first := next[health[indices[0]].UID].State
		if slices.ContainsFunc(indices, func(i int) bool { return next[health[i].UID].State != first }) {
			for _, i := range indices {
				health[i].RestoreSplit = true
			}
		}
	}
	f.rememberOutcomes(next)
}

func (f *Fleet) probe() []NodeHealth {
	nodes := f.Nodes()
	type result struct {
		i int
		h NodeHealth
	}
	answers := make(chan result, len(nodes))
	out := make([]NodeHealth, len(nodes))
	for i, n := range nodes {
		out[i].NodeAddress = n
		go func(i int, n NodeAddress) {
			answers <- result{i, f.inspect(n)}
		}(i, n)
	}
	timer := time.NewTimer(healthWait)
	defer timer.Stop()
wait:
	for range nodes {
		select {
		case p := <-answers:
			out[p.i] = p.h
		case <-timer.C:
			break wait
		}
	}
	if f.onDenied != nil {
		granted, denied := -1, -1
		for _, h := range out {
			if h.denied {
				denied = max(denied, h.Revision)
			} else if h.Online && !h.Mismatch && h.PendingUntil == 0 {
				granted = max(granted, h.Revision)
			}
		}
		if denied >= 0 && denied >= granted {
			f.onDenied(denied)
		}
	}
	f.markRestoreSplits(out)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, n := range nodes {
		h := &out[i]
		if !h.Online {
			last := f.seen[n.ID]
			last.NodeAddress = n
			last.Online = false
			last.LatencyMs = 0
			last.Status = "offline"
			last.RestoreSplit = h.RestoreSplit
			last.Busy, last.Actor = "", ""
			last.Error = h.Error
			last.Code = h.Code
			if last.Error == "" {
				last.Code = fault.NoReply
				last.Error = "the node did not answer in time"
			}
			*h = last
		}
		if f.nodes[n.ID] == n {
			f.seen[n.ID] = *h
		}
	}
	return out
}

func (f *Fleet) Settled(written []WriteResult, wait time.Duration) (bool, string) {
	waiting := map[int]WriteResult{}
	for _, one := range written {
		if one.OK && one.Restarting {
			waiting[one.NodeID] = one
		}
	}
	deadline := time.Now().Add(wait)
	for len(waiting) > 0 && time.Now().Before(deadline) {
		time.Sleep(settleStep)
		for _, h := range f.Health() {
			one, ok := waiting[h.ID]
			if !ok || !h.Online || h.Mismatch || h.Network != f.network || h.PendingUntil != 0 {
				continue
			}
			if one.started > 0 && h.started > 0 && h.started != one.started && h.stamp() == one.target {
				delete(waiting, h.ID)
			}
		}
	}
	var missing []string
	for _, one := range written {
		if _, ok := waiting[one.NodeID]; ok {
			missing = append(missing, one.Tag)
		}
	}
	return len(missing) == 0, strings.Join(missing, ", ")
}

const settleStep = 700 * time.Millisecond

const healthWait = 2500 * time.Millisecond
