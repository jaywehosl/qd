//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/blocklist"
	"github.com/jaywehosl/qd/internal/dnsproxy"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/store"
	"github.com/jaywehosl/qd/internal/update"
)

type nodeInfo struct {
	Joining      bool                 `json:"joining,omitempty"`
	Started      int64                `json:"started"`
	Restore      *store.RestoreResult `json:"restore,omitempty"`
	Change       *store.Change        `json:"change,omitempty"`
	Busy         string               `json:"busy,omitempty"`
	Actor        string               `json:"actor,omitempty"`
	UID          string               `json:"uid"`
	Network      string               `json:"network"`
	Digest       string               `json:"digest"`
	PendingUntil int64                `json:"pendingUntil,omitempty"`
	ID           int                  `json:"id"`
	Tag          string               `json:"tag"`
	Role         string               `json:"role"`
	Revision     int                  `json:"revision"`
	UptimeSec    int64                `json:"uptimeSecs"`
	Platform     string               `json:"platform"`
	Version      string               `json:"version"`
	CPUPct       float64              `json:"cpuPct"`
	MemPct       float64              `json:"memPct"`
}

type controlState struct {
	bootstrapUID string
	tag          string
	role         string
	address      string
	uuid         string
	enable       bool
	key          string
	id           int
	port         int
	base         atomic.Pointer[store.DB]
	dbPath       string
	admin        sync.RWMutex
	lease        writeLease
	upload       *incomingDB
	started      time.Time
	syncing      sync.Mutex
	metrics      *metrics
	logs         *logRing
	restart      func()

	netKey  *qdcrypt.Key
	dnsUp   string
	dnsDown string

	node  *qsrv.Node
	gate  *gate
	shelf *update.Shelf
	exits int
	watch *presence
	epoch int64

	dns   *dnsproxy.Resolver
	lists *blocklist.Lists
	ech   *echHolder

	confPath string
}

var clientOps = map[string]bool{
	"whoami": true,
	"join":   true,
	"bye":    true,
	"dns":    true,
}

func (state *controlState) data() *store.DB { return state.base.Load() }

func (state *controlState) mayAdminister(auth string) bool {
	if auth == "" {
		return false
	}
	clients, err := state.data().Clients()
	if err != nil {
		return false
	}
	for _, c := range clients {
		if c.Admin && c.Enable && auth == c.UUID && (c.ExpiryAt == 0 || c.ExpiryAt > time.Now().UnixMilli()) {
			return true
		}
	}
	return false
}

func (state *controlState) joining(network *netstate.State) bool {
	if state.bootstrapUID == "" {
		return false
	}
	self := network.Node(state.id)
	return self != nil && self.UID == state.bootstrapUID
}

func handleControl(state *controlState, req request) response {
	edit := editOps[req.Op]
	write := edit || netstate.Maintenance(req.Op)
	if write || strings.HasPrefix(req.Op, "db.") {
		state.admin.Lock()
		defer state.admin.Unlock()
	} else if req.Op != "dns" {
		state.admin.RLock()
		defer state.admin.RUnlock()
	}
	if !clientOps[req.Op] {
		if !state.mayAdminister(req.Auth) {
			return response{Code: fault.Access, Error: "not an administrator of this network"}
		}
		if !state.enable && req.Op != "db.editStatus" && req.Op != "db.release" && req.Op != "db.status" {
			_, pending, retired, err := state.data().SubscriptionVersion(state.id)
			if err != nil {
				return rejected(err)
			}
			if retired && !pending {
				return response{Code: fault.Excluded, Error: "this installation was removed from the network"}
			}
		}
	}

	if write {
		var b struct{ Lease string }
		if err := json.Unmarshal(req.Body, &b); err != nil {
			return rejected(err)
		}
		if err := state.requireLease(req.Auth, b.Lease, "edit"); err != nil {
			return rejected(err)
		}
		if op, err := state.data().Pending(); err != nil {
			return rejected(err)
		} else if op != nil {
			return response{Code: fault.Awaiting, Error: "a restore awaits confirmation"}
		}
		defer state.traceWrite(req)()
		if edit {
			return state.editConfig(req)
		}
		switch req.Op {
		case "sessions.reset", "addresses.forget", "exits.forget":
			var target struct {
				ClientID int
				UID      string
				Base     store.Stamp
			}
			if err := json.Unmarshal(req.Body, &target); err != nil {
				return rejected(err)
			}
			s, err := state.data().Snapshot()
			if err != nil {
				return rejected(err)
			}
			if s.Stamp() != target.Base || !s.HasClient(target.ClientID, target.UID) {
				return response{Code: fault.Changed, Error: "client changed, refresh the list"}
			}
		}
	}

	switch req.Op {
	case "db.reserve", "db.release":
		return state.reserve(req)
	case "admin.history":
		rows, err := state.data().Journal()
		if err != nil {
			return rejected(err)
		}
		return reply(req, rows)
	case "hello":
		config, err := state.data().Snapshot()
		if err != nil {
			return rejected(err)
		}
		self := config.Node(state.id)
		if self == nil {
			return response{Code: fault.Identity, Error: "local node is absent from the configuration"}
		}
		var until int64
		if p, err := state.data().Pending(); err != nil {
			return rejected(err)
		} else if p != nil {
			until = p.Deadline
		}
		latest := state.metrics.Latest()
		var mode, actor string
		if state.lease.active() {
			mode, actor = state.lease.mode, state.lease.actor
		}
		restore := state.data().LastRestore()
		if until > 0 {
			mode = "restore"
			if restore != nil {
				actor = restore.Actor
			}
		}
		return reply(req, nodeInfo{
			Joining: state.joining(&config.State),
			Started: state.started.UnixMilli(),
			Restore: restore,
			Change:  state.data().LastChange(config.Revision),
			Busy:    mode, Actor: actor,
			UID: self.UID, Network: config.NetworkID(), Digest: config.Stamp().Digest, PendingUntil: until,
			CPUPct:    latest.CPU,
			MemPct:    latest.Mem,
			ID:        state.id,
			Tag:       state.tag,
			Role:      state.role,
			Revision:  config.Revision,
			UptimeSec: int64(time.Since(state.started).Seconds()),
			Platform:  runtime.GOOS + "/" + runtime.GOARCH,
			Version:   version,
		})

	case "whoami":
		var body struct {
			Token string `json:"token"`
			deviceClaim
		}
		json.Unmarshal(req.Body, &body)
		var revision int
		var pending bool
		if body.Token != "" {
			var retired bool
			var err error
			revision, pending, retired, err = state.data().SubscriptionVersion(state.id)
			if err != nil {
				return response{Error: "subscription status unavailable"}
			}
			if retired && !pending {
				return response{Code: fault.Retired, Error: "node removed from the network"}
			}
			state.watch.Checked(qdcrypt.SessionID(body.Token), body.Fingerprint)
		}
		answer := state.whoami(body.Token, body.deviceClaim)
		if answer["joining"] == true {
			return response{Code: fault.NoEntry, Error: "node awaiting its initial synchronization"}
		}
		if pending {
			answer["restoring"] = true
		}
		if answer["known"] == true {
			answer["revision"] = revision
		}
		return reply(req, answer)

	case "panel.view", "nodes.list", "entrypoints.list", "groups.list", "clients.list", "dns.records", "network.settings":
		config, err := state.data().Snapshot()
		if err != nil {
			return rejected(err)
		}
		if state.joining(&config.State) {
			return response{Code: fault.Joining, Error: "node awaiting its initial synchronization"}
		}
		stamp := config.Stamp()
		var read struct{ Expected *store.Stamp }
		if len(req.Body) > 0 && json.Unmarshal(req.Body, &read) != nil {
			return response{Error: "invalid read request"}
		}
		if read.Expected != nil && *read.Expected != stamp {
			return response{Code: fault.Changed, Error: "configuration changed during read"}
		}
		return reply(req, config.Rows(req.Op, stamp))

	case "status":
		return reply(req, state.machineStatus())

	case "join":
		var joining struct {
			Token string `json:"token"`
			deviceClaim
		}
		json.Unmarshal(req.Body, &joining)
		if answer := state.whoami(joining.Token, joining.deviceClaim); answer["carried"] != true {
			return reply(req, answer)
		}
		if joining.Token != "" {
			state.watch.Joining(qdcrypt.SessionID(joining.Token), joining.Fingerprint)
		}
		return reply(req, map[string]bool{"joined": true})

	case "bye":
		var body struct {
			Token string `json:"token"`
			deviceClaim
		}
		json.Unmarshal(req.Body, &body)
		if body.Token != "" && state.servesClients() {
			state.watch.Leaving(qdcrypt.SessionID(body.Token), body.Fingerprint)
		}
		return reply(req, map[string]bool{"gone": true})

	case "sessions.reset":
		var body struct {
			ClientID int      `json:"clientId"`
			Sessions []uint32 `json:"sessions"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil || body.ClientID <= 0 || len(body.Sessions) != 1 {
			return response{Error: "expected one client session"}
		}
		clients, err := state.data().Clients()
		if err != nil {
			return rejected(err)
		}
		for _, c := range clients {
			if c.ID != body.ClientID || c.UUID == "" || qdcrypt.SessionID(c.UUID) != body.Sessions[0] {
				continue
			}
			if err = state.data().ResetTraffic(c.ID); err != nil {
				return rejected(err)
			}
			state.node.Reset(body.Sessions[0])
			return reply(req, map[string]int{"reset": 1})
		}
		return response{Code: fault.Changed, Error: "client changed before resetting traffic"}

	case "exits.forget":
		var body struct {
			ClientID int `json:"clientId"`
			NodeID   int `json:"nodeId"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return rejected(err)
		}
		gone, err := state.data().ForgetExit(body.ClientID, body.NodeID)
		if err != nil {
			return rejected(err)
		}
		return reply(req, map[string]int{"forgotten": gone})

	case "addresses.forget":
		var body struct {
			ClientID int    `json:"clientId"`
			IP       string `json:"ip"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return rejected(err)
		}
		gone, err := 0, error(nil)
		if body.IP == "" {
			gone, err = state.data().ForgetAddresses(body.ClientID)
		} else {
			gone, err = state.data().ForgetAddress(body.ClientID, body.IP)
		}
		if err != nil {
			return rejected(err)
		}
		return reply(req, map[string]int{"forgotten": gone})

	case "dns":
		return state.resolve(req)

	case "dns.stats":
		var said struct {
			dnsproxy.Stats
			Blocked uint64 `json:"blocked"`
		}
		if state.dns != nil {
			said.Stats = state.dns.Stats()
		}
		said.Blocked = state.lists.Hits()
		return reply(req, said)

	case "dns.lists":
		return reply(req, state.lists.Status())

	case "dns.lists.refresh":
		state.lists.Refresh()
		return reply(req, map[string]bool{"asked": true})

	case "dns.flush":
		if state.dns != nil {
			state.dns.Flush()
		}
		return reply(req, map[string]bool{"flushed": true})

	case "clients.stats":
		clients, err := state.data().Clients()
		if err != nil {
			return rejected(err)
		}
		identities := make(map[int]string, len(clients))
		for _, c := range clients {
			identities[c.ID] = c.UID
		}
		traffic, err := state.data().Traffic()
		if err != nil {
			return rejected(err)
		}
		addresses, err := state.data().Addresses()
		if err != nil {
			return rejected(err)
		}
		devices, err := state.data().Devices()
		if err != nil {
			return rejected(err)
		}
		mine, err := state.data().TrafficFrom(state.id)
		if err != nil {
			return rejected(err)
		}
		exits, err := state.data().Exits()
		if err != nil {
			return rejected(err)
		}
		return reply(req, map[string]any{
			"traffic": traffic, "mine": mine, "addresses": addresses, "devices": devices,
			"exits": exits, "identities": identities,
		})

	case "sessions":
		return reply(req, state.sessionStats())

	case "history":
		var body struct {
			Key    string `json:"key"`
			Bucket int    `json:"bucket"`
			Window int    `json:"window"`
		}
		json.Unmarshal(req.Body, &body)
		return reply(req, state.metrics.Series(body.Key, body.Bucket, body.Window))

	case "history.export":
		return reply(req, state.metrics.Export())

	case "logs":
		var body struct {
			Rows  int    `json:"rows"`
			Level string `json:"level"`
		}
		json.Unmarshal(req.Body, &body)
		return reply(req, state.logs.Tail(body.Rows, body.Level))

	case "logs.clear":
		var body struct {
			Level string `json:"level"`
		}
		json.Unmarshal(req.Body, &body)
		return reply(req, map[string]int{"cleared": state.logs.Forget(body.Level)})

	case "restart":
		state.restartSoon()
		return reply(req, map[string]bool{"restarting": true})

	case "db.get":
		return state.dbRead(req)

	case "db.stage":
		return state.dbWrite(req)
	case "db.apply", "db.status", "db.confirm", "db.rollback", "db.ancestor", "db.discard", "db.removed", "db.editStatus":
		return state.dbCommand(req)

	default:
		return response{OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
}

func (state *controlState) servesClients() bool {
	return state.role != string(netstate.RoleEgress)
}

func (state *controlState) restartSoon() {
	go func() {
		time.Sleep(300 * time.Millisecond)
		state.restart()
	}()
}

func peerAddresses(network *netstate.State) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, n := range network.Nodes {
		if n.Address == "" || seen[n.Address] {
			continue
		}
		seen[n.Address] = true
		out = append(out, n.Address)
	}
	return out
}

func reachableBy(network *netstate.State, group *netstate.Group) []map[string]any {
	out := []map[string]any{}
	if group == nil {
		return out
	}
	for _, id := range group.EntrypointIDs {
		for _, e := range network.Entrypoints {
			if e.ID != id || !e.Enable {
				continue
			}
			n := network.Node(e.NodeID)
			if n == nil || !n.Enable || n.Address == "" || n.Role == netstate.RoleEgress {
				continue
			}
			out = append(out, map[string]any{
				"id": e.ID, "name": n.Tag, "address": n.Address, "port": e.Port,
			})
		}
	}
	return out
}

func (state *controlState) carries(network *netstate.State, group *netstate.Group) bool {
	if group == nil {
		return false
	}
	for _, id := range group.EntrypointIDs {
		for _, e := range network.Entrypoints {
			if e.ID == id && e.Enable && e.NodeID == state.id {
				return true
			}
		}
	}
	return false
}

func (state *controlState) whoami(token string, claim deviceClaim) map[string]any {
	if token == "" {
		return map[string]any{"admin": false}
	}

	network, err := state.data().LoadState()
	if err != nil {
		return map[string]any{"admin": false}
	}
	if state.joining(network) {
		return map[string]any{"joining": true}
	}

	for _, c := range network.Clients {
		if c.UUID != token {
			continue
		}

		settings, _ := state.data().NetworkSettings()
		group := network.Group(c.GroupID)
		expired := c.ExpiryAt > 0 && c.ExpiryAt <= time.Now().UnixMilli()
		answer := map[string]any{
			"allowExit":      c.MayExit(group),
			"refreshMinutes": settings.RefreshMinutes,
			"fixedRate":      settings.BrutalMbit,
			"bbrProfile":     settings.BBRProfile,
			"known":          true,
			"admin":          c.Admin && c.Enable && !expired,
			"tag":            c.Tag,
			"id":             c.ID,
			"enable":         c.Enable,
			"expired":        expired,
			"carried":        c.Enable && !expired && state.enable && state.servesClients() && state.carries(network, group),
			"entrypoints":    reachableBy(network, group),
		}
		if c.Admin && c.Enable && !expired {
			answer["peers"] = peerAddresses(network)
		}
		if _, list := state.ech.current(); len(list) > 0 {
			answer["ech"] = list
		}
		if settings.ClientVersion != "" {
			verdict := judged(settings, group, claim)
			answer["update"] = map[string]any{"version": settings.ClientVersion, "state": verdict}
			if verdict == update.Required && answer["carried"] == true {
				answer["carried"] = false
				answer["refused"] = fmt.Sprintf("This client is too old for the network: update qd to %s.", settings.ClientVersion)
				answer["refusalCode"] = fault.Outdated
			}
		}
		if answer["carried"] == true {
			if refused := state.admit(c, group, claim); refused != nil {
				answer["carried"] = false
				answer["refused"] = refused.Error()
				answer["refusalCode"] = fault.Of(refused)
			}
		} else if c.Enable && !expired {
			state.seeAgain(c, claim)
		}
		return answer
	}

	return map[string]any{"known": false, "admin": false, "carried": false}
}

func (state *controlState) selfRow() (netstate.Node, bool) {
	nodes, err := state.data().Nodes()
	if err != nil {
		return netstate.Node{}, false
	}
	if state.uuid != "" {
		for _, n := range nodes {
			if n.UUID == state.uuid {
				return n, true
			}
		}
	}
	if state.address != "" {
		for _, n := range nodes {
			if n.Address == state.address {
				return n, true
			}
		}
	}
	for _, n := range nodes {
		if n.ID == state.id {
			return n, true
		}
	}
	return netstate.Node{}, false
}

func (state *controlState) applySelf() {
	n, found := state.selfRow()
	if !found {
		return
	}

	if n.Enable != state.enable {
		state.enable = n.Enable
		if n.Enable {
			fmt.Printf("carrying   on\n")
		} else {
			fmt.Printf("carrying   off — answers the panel and subscription checks, takes no client traffic\n")
		}
	}
	if n.ID != state.id {
		fmt.Printf("identity   this node is #%d now, was #%d\n", n.ID, state.id)
		state.id = n.ID
	}
	if n.Tag != state.tag {
		state.tag = n.Tag
	}
	if n.DNSPrimary != state.dnsUp || n.DNSSecondary != state.dnsDown {
		state.dnsUp, state.dnsDown = n.DNSPrimary, n.DNSSecondary
		state.reloadResolver()
		fmt.Printf("resolver   this node now answers from %s\n", state.upstreamsSaid())
	}
	if string(n.Role) != state.role {
		fmt.Printf("role       changed to %s, restarting\n", n.Role)
		state.restartSoon()
	}
}

func (state *controlState) machineStatus() map[string]any {
	s := state.metrics.Latest()
	mt, st := state.metrics.Totals()
	memTotal, swapTotal := uint64(mt), uint64(st)
	memUsed := uint64(mt * s.Mem / 100)
	swapUsed := uint64(st * s.Swap / 100)
	diskUsed, diskTotal := diskBytes("/")

	return map[string]any{
		"cpu":        s.CPU,
		"cpuCores":   runtime.NumCPU(),
		"logicalPro": runtime.NumCPU(),
		"loads":      []float64{s.Load1, s.Load5, s.Load15},
		"mem":        map[string]any{"current": memUsed, "total": memTotal},
		"swap":       map[string]any{"current": swapUsed, "total": swapTotal},
		"disk":       map[string]any{"current": diskUsed, "total": diskTotal},
		"netIO":      map[string]any{"up": s.NetUp, "down": s.NetDown},
		"tcpCount":   int(s.TCPCount),
		"udpCount":   int(s.UDPCount),
		"uptime":     hostUptime(),
		"appUptime":  int64(time.Since(state.started).Seconds()),
		"online":     int(s.Online),
		"nodeId":     state.id,
		"tag":        state.tag,
	}
}

func (state *controlState) followPort() {
	if state.id == 0 {
		return
	}
	rows, err := state.data().Nodes()
	if err != nil {
		return
	}
	for _, n := range rows {
		if n.ID != state.id || n.Port <= 0 || n.Port == state.port {
			continue
		}
		fmt.Printf("port       moving from %d to %d, restarting\n", state.port, n.Port)
		keepPort(state.confPath, n.Port)
		state.restartSoon()
		return
	}
}

func reply(req request, body any) response {
	encoded, err := json.Marshal(body)
	if err != nil {
		return rejected(err)
	}
	return response{OK: true, Body: encoded}
}

func (state *controlState) mySession() uint32 {
	if state.uuid == "" {
		return 0
	}
	return qdcrypt.SessionID(state.uuid)
}

var editOps = map[string]bool{
	"nodes.save": true, "nodes.delete": true,
	"entrypoints.save": true, "entrypoints.delete": true,
	"groups.members": true, "groups.save": true, "groups.delete": true,
	"clients.save": true, "clients.delete": true,
	"network.settings.save": true,
	"dns.records.save":      true, "dns.records.delete": true,
	"devices.block":  true,
	"devices.forget": true,
}

func (state *controlState) traceWrite(req request) func() {
	was, _ := state.data().Version()
	began := time.Now()
	size := len(req.Body)

	return func() {
		now, _ := state.data().Version()
		took := time.Since(began)
		if now != was {
			fmt.Printf("write      %-22s body %5d B  revision %d -> %d  in %s\n",
				req.Op, size, was, now, took.Round(time.Millisecond))
			return
		}
		fmt.Printf("write      %-22s body %5d B  revision %d (unchanged)  in %s\n",
			req.Op, size, was, took.Round(time.Millisecond))
	}
}

func askNode(state *controlState, op string, body []byte, auth string) (any, error) {
	answer := handleControl(state, request{Op: op, Body: body, Auth: auth})
	if !answer.OK {
		if answer.Code == "" && !clientOps[op] {
			answer.Code = fault.Rejected
		}
		return nil, fault.New(answer.Code, answer.Error)
	}
	if len(answer.Body) == 0 {
		return nil, nil
	}
	return json.RawMessage(answer.Body), nil
}

type request struct {
	Op   string
	Body []byte
	Auth string
}

type response struct {
	Code  fault.Code
	OK    bool
	Error string
	Body  []byte
}

func rejected(err error) response {
	return response{Code: fault.Of(err), Error: err.Error()}
}
