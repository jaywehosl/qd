package clientapi

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/pace"
	"github.com/jaywehosl/qd/internal/update"
)

type Entrypoint struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

type Standing struct {
	Revision       int          `json:"revision"`
	Restoring      bool         `json:"restoring"`
	Known          bool         `json:"known"`
	Carried        bool         `json:"carried"`
	Enable         bool         `json:"enable"`
	Expired        bool         `json:"expired"`
	Tag            string       `json:"tag"`
	AllowExit      bool         `json:"allowExit"`
	RefreshMinutes int          `json:"refreshMinutes"`
	Denied         string       `json:"refused"`
	RefusalCode    fault.Code   `json:"refusalCode"`
	Entrypoints    []Entrypoint `json:"entrypoints"`
	Admin          bool         `json:"admin"`
	FixedRate      int          `json:"fixedRate"`
	BBRProfile     string       `json:"bbrProfile"`
	Peers          []string     `json:"peers"`
	ECH            []byte       `json:"ech"`
	Update         *Offer       `json:"update"`
}

func (s Standing) refusal() error {
	if s.Carried {
		return nil
	}
	switch {
	case !s.Known:
		return fault.New(fault.Subscription, "This subscription is no longer valid. Ask your administrator for a new link.")
	case !s.Enable:
		return fault.New(fault.Disabled, "This subscription was disabled by the administrator.")
	case s.Expired:
		return fault.New(fault.Expired, "This subscription has expired.")
	case s.Entrypoints != nil && len(s.Entrypoints) == 0 && s.Denied == "":
		return fault.New(fault.NoEntry, "no entrypoint available for this subscription")
	case s.Denied == "":
		return nil
	}
	code := s.RefusalCode
	switch code {
	case fault.Blocked, fault.DeviceLimit, fault.Outdated:
	default:
		switch {
		case s.Denied == "this device has been blocked by the administrator":
			code = fault.Blocked
		case s.Denied == "this subscription already uses its allowance of devices":
			code = fault.DeviceLimit
		case strings.HasPrefix(s.Denied, "This client is too old for the network: update qd to "):
			code = fault.Outdated
		default:
			code = fault.Refused
		}
	}
	return fault.New(code, s.Denied)
}

func (s Standing) sameSubscription(other Standing) bool {
	return s.Admin == other.Admin && s.Enable == other.Enable && s.Expired == other.Expired &&
		s.AllowExit == other.AllowExit && s.RefreshMinutes == other.RefreshMinutes &&
		s.FixedRate == other.FixedRate && s.BBRProfile == other.BBRProfile &&
		(s.Entrypoints == nil) == (other.Entrypoints == nil) &&
		slices.Equal(s.Entrypoints, other.Entrypoints) && slices.Equal(s.Peers, other.Peers)
}

func claim(me Device, token string) map[string]any {
	return map[string]any{
		"token": token, "device": me.ID, "platform": me.Platform,
		"model": me.Model, "kind": me.Kind, "name": me.Name,
		"version": update.Version, "build": update.Kind,
	}
}

type Asker interface {
	Ask(endpoint, op, auth string, body any, out any) error
	Open(endpoint, path string) (io.ReadCloser, error)
}

func Announce(op string, nodes []clientstate.Node, token string, me Device, wire Asker) int {
	if wire == nil || token == "" {
		return 0
	}

	body := claim(me, token)
	var heard atomic.Int32
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		go func(where string) {
			defer wg.Done()
			if err := wire.Ask(where, op, token, body, nil); err == nil {
				heard.Add(1)
			}
		}(n.Endpoint())
	}
	wg.Wait()
	return int(heard.Load())
}

func (a *API) sweep() {
	a.probe(false, "")
}

func (a *API) take() (int, error) {
	return a.probe(true, "")
}

func (a *API) probe(apply bool, verb string) (int, error) {
	a.subMu.Lock()
	sub, err := a.db.Subscription()
	if err != nil || !sub.Imported {
		a.subMu.Unlock()
		if err == nil && verb != "" {
			err = fault.New(fault.Subscription, "nothing imported yet")
		}
		return 0, err
	}
	nodes, err := a.db.SubscriptionNodes(sub)
	wire := a.platform.Wire()
	a.subMu.Unlock()
	if err != nil {
		return 0, err
	}
	if len(nodes) == 0 && sub.RefreshNodes != "" {
		return 0, fault.New(fault.NoEntry, "no subscription contact remains")
	}
	if wire == nil {
		nodes = nil
	}

	type result struct {
		id       int
		endpoint string
		latency  int
		standing Standing
		err      error
	}
	results := make(chan result, len(nodes))
	body := claim(a.platform.Identify(), sub.Key)

	for _, n := range nodes {
		go func(n clientstate.Node) {
			var answer Standing
			began := time.Now()
			if err := wire.Ask(n.Endpoint(), "whoami", sub.Key, body, &answer); err != nil {
				results <- result{id: n.ID, endpoint: n.Endpoint(), latency: -1, err: err}
				return
			}
			results <- result{n.ID, n.Endpoint(), int(time.Since(began).Milliseconds()), answer, nil}
		}(n)
	}

	reached := 0
	var restoring, conflict, unknown bool
	denied := -1
	var best Standing
	var from string
	answered := make(map[int]result, len(nodes))
	deadline := time.After(sweepWait)
collect:
	for range nodes {
		select {
		case r := <-results:
			answered[r.id] = r
			if r.latency < 0 {
				continue
			}
			got := r.standing
			restoring = restoring || got.Restoring
			if !got.Known {
				unknown = true
			} else if !got.Admin || !got.Enable || got.Expired {
				denied = max(denied, got.Revision)
			}
			if reached == 0 || got.Known && (!best.Known || got.Revision > best.Revision) {
				best, from, conflict = got, r.endpoint, false
			} else if got.Known && got.Revision == best.Revision {
				if !got.sameSubscription(best) {
					conflict = true
				} else if got.Carried && !best.Carried {
					best, from = got, r.endpoint
				}
			}
			reached++
		case <-deadline:
			break collect
		}
	}
	a.subMu.Lock()
	defer a.subMu.Unlock()
	current, err := a.db.Subscription()
	if err != nil {
		return 0, err
	}
	if current.Key != sub.Key || current.CreatedAt != sub.CreatedAt || current.Revision != sub.Revision || current.RefreshNodes != sub.RefreshNodes {
		return 0, errors.New("subscription changed while checking nodes")
	}
	if !restoring && reached > 0 {
		if unknown && current.Admin {
			denied = max(denied, current.Revision)
		}
		if denied >= current.Revision && (denied >= best.Revision || unknown) && (current.Admin || denied > current.AdminDenied) {
			if err := a.db.SetAdminAt(current, denied, false); err != nil {
				return 0, err
			}
		}
	}
	var paused error
	switch {
	case restoring:
		paused = fault.New(fault.Restoring, "Subscription unchanged while a restore awaits confirmation.")
	case conflict:
		paused = fault.New(fault.Disagreement, "Nodes disagree about the subscription at the same revision.")
	case best.Known && best.Revision < sub.Revision:
		paused = fault.New(fault.Stale, "Only older subscription data is available.")
	}
	contacts := make([]clientstate.Node, 0, len(nodes))
	retired := make(map[string]bool)
	for _, n := range nodes {
		if fault.Of(answered[n.ID].err) == fault.Retired {
			retired[n.Endpoint()] = true
			continue
		}
		contacts = append(contacts, n)
		if sub.RefreshNodes != "" {
			continue
		}
		if r, ok := answered[n.ID]; ok && r.latency >= 0 {
			a.db.MarkReach(n, r.latency, true)
			if paused == nil && r.standing.Known {
				a.db.PutECH(n.Address, r.standing.ECH)
			}
		} else {
			a.db.MarkReach(n, -1, false)
		}
	}
	now := time.Now().UnixMilli()
	if paused != nil {
		a.keepOffer(nil, "", "", 0)
		if verb != "" {
			a.db.Notify("warning", string(fault.Of(paused)), now)
			return 0, paused
		}
		if !apply {
			return 0, paused
		}
		return 0, nil
	}
	if reached == 0 {
		if apply && len(contacts) < len(nodes) {
			var active []clientstate.Node
			if sub.RefreshNodes == "" {
				active = contacts
			}
			if err := a.db.SaveRoutes(sub, sub.Revision, active, contacts); err != nil {
				return 0, err
			}
			if len(contacts) == 0 {
				a.platform.Stop()
				a.db.Notify("warning", string(fault.NoEntry), now)
				return 0, fault.New(fault.NoEntry, "all subscription contacts were removed")
			}
		}
		if verb != "" {
			code := fault.Unreachable
			if len(nodes) > 0 && len(answered) == len(nodes) {
				failures := make([]error, 0, len(nodes))
				for _, n := range nodes {
					failures = append(failures, answered[n.ID].err)
				}
				code = fault.Of(fault.Attempts(failures, " / "))
			}
			a.db.Notify("warning", string(code), now)
			return 0, fault.New(code, "no entrypoint answered")
		}
		return 0, nil
	}
	var alternate string
	fastest := -1
	offer := best.Update
	if !best.Known {
		offer = nil
	}
	for _, r := range answered {
		other := r.standing
		if r.endpoint == from || r.err != nil || !other.Known || other.Revision != best.Revision {
			continue
		}
		if !offer.same(other.Update) {
			offer = nil
			if !apply {
				a.keepOffer(nil, "", "", 0)
				return 0, fault.New(fault.Disagreement, "Nodes disagree about the client update at the same revision.")
			}
			break
		}
		if fastest < 0 || r.latency < fastest {
			alternate, fastest = r.endpoint, r.latency
		}
	}
	a.keepOffer(offer, from, alternate, best.Revision)
	if !apply {
		return reached, nil
	}
	if err := a.adoptEntrypoints(sub, best, contacts, retired); err != nil {
		if verb != "" && fault.Of(err) == fault.InvalidRoutes {
			a.db.Notify("warning", string(fault.InvalidRoutes), now)
		}
		return 0, err
	}
	if best.Known && best.Admin && best.Enable && !best.Expired && !unknown && best.Revision > current.AdminDenied {
		if !current.Admin {
			if err := a.db.SetAdminAt(current, best.Revision, true); err != nil {
				return 0, err
			}
		}
		a.adoptPeers(best)
	}
	a.adoptNetworkDefaults(best)
	if refusal := best.refusal(); refusal != nil {
		a.platform.Stop()
		if fault.Of(refusal) != fault.NoEntry || sub.RefreshNodes == "" {
			a.db.Notify("error", string(fault.Of(refusal)), now)
		}
		return reached, refusal
	}
	if verb != "" {
		a.db.SetLastRefresh(now)
		a.db.Notify("info", fmt.Sprintf("Subscription %s: %d of %d servers reachable.", verb, reached, len(nodes)), now)
	}
	return reached, nil
}

const sweepWait = pace.ControlWait

type Offer struct {
	Version string         `json:"version"`
	State   update.Verdict `json:"state"`
}

func (o *Offer) same(other *Offer) bool {
	return o == other || o != nil && other != nil && *o == *other
}
