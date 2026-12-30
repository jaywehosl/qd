package panel

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/localapi"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qwire"
)

const seatIdle = 2 * time.Minute

type Seat struct {
	vault DeviceVault
	db    *clientstate.DB
	wire  *qwire.Dialer

	mu      sync.Mutex
	fleet   *Fleet
	api     *API
	mux     *http.ServeMux
	stop    chan struct{}
	entered bool
	touched time.Time
	retryAt time.Time

	finding sync.Mutex
	opening sync.Mutex
}

func NewSeat(key *qdcrypt.Key, db *clientstate.DB, wire *qwire.Dialer, vault ...DeviceVault) *Seat {
	s := &Seat{db: db, wire: wire, vault: systemVault}
	if len(vault) != 0 {
		s.vault = vault[0]
	}
	s.SetKey(key)
	return s
}

func (s *Seat) opened() {
	s.opening.Lock()
	defer s.opening.Unlock()
	s.discover()
	s.mu.Lock()
	first := !s.entered || time.Since(s.touched) >= seatIdle
	fleet := s.fleet
	s.mu.Unlock()
	if first && s.active(fleet) && fleet.hasNodes() {
		fleet.readHealth()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fleet != fleet {
		return
	}
	s.touched = time.Now()
	s.entered = true
}

func (s *Seat) active(fleet *Fleet) bool {
	if fleet == nil {
		return false
	}
	sub, err := s.db.Subscription()
	if err != nil || !sub.Imported || !sub.Admin || sub.CreatedAt != fleet.created || sub.Key != fleet.Token() {
		return false
	}
	current, _ := s.handler()
	return current == fleet
}

func (s *Seat) open(fleet *Fleet) bool {
	s.mu.Lock()
	open := s.entered && s.fleet == fleet && time.Since(s.touched) < seatIdle
	s.mu.Unlock()
	return open && s.active(fleet)
}

func (s *Seat) SetKey(key *qdcrypt.Key) {
	sub, err := s.db.Subscription()
	if key == nil || err != nil || !sub.Imported {
		s.mu.Lock()
		if s.stop != nil {
			close(s.stop)
		}
		s.fleet, s.api, s.mux, s.stop = nil, nil, nil, nil
		s.entered = false
		s.mu.Unlock()
		return
	}

	fleet := NewFleet(*key, s.wire)
	fleet.SetToken(sub.Key)
	fleet.SetTag(sub.Tag)
	fleet.created = sub.CreatedAt
	mux := http.NewServeMux()
	api := NewAPI(fleet, s.db.AdminSession(sub))
	api.vault = s.vault
	api.Routes(mux)
	fleet.onDenied = func(revision int) {
		current, err := s.db.Subscription()
		if err != nil || !current.Admin || current.Key != sub.Key || current.CreatedAt != sub.CreatedAt {
			return
		}
		if revision == 0 {
			revision = current.Revision
		}
		if revision < current.Revision {
			return
		}
		if err := s.db.SetAdminAt(current, revision, false); err != nil {
			fmt.Printf("admin    recording access change: %v\n", err)
			return
		}
		api.cache.forget()
	}

	stop := make(chan struct{})
	fleet.stop = stop

	s.mu.Lock()
	was := s.stop
	s.entered = false
	s.retryAt = time.Time{}
	s.fleet, s.api, s.mux, s.stop = fleet, api, mux, stop
	s.mu.Unlock()

	if was != nil {
		close(was)
	}
	go s.discover()
	go api.Converge(stop, func() bool {
		if !s.open(fleet) {
			return false
		}
		s.discover()
		return true
	})
}

func (s *Seat) Feed() []localapi.Push {
	s.mu.Lock()
	api := s.api
	s.mu.Unlock()
	if api == nil || !s.active(api.fleet) {
		return nil
	}

	out := []localapi.Push{}
	for name, payload := range api.Live() {
		out = append(out, localapi.Push{Type: name, Payload: payload})
	}
	if !s.active(api.fleet) {
		return nil
	}
	s.mu.Lock()
	if s.api == api && s.entered {
		s.touched = time.Now()
	}
	s.mu.Unlock()
	return out
}

func (s *Seat) handler() (*Fleet, *http.ServeMux) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fleet, s.mux
}

func (s *Seat) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.opened()
	fleet, mux := s.handler()
	if mux == nil || !s.active(fleet) {
		http.NotFound(w, r)
		return
	}
	mux.ServeHTTP(w, r)
}

func (s *Seat) discover() {
	s.finding.Lock()
	defer s.finding.Unlock()

	s.mu.Lock()
	fleet, api := s.fleet, s.api
	if fleet == nil || time.Now().Before(s.retryAt) || fleet.hasNodes() {
		s.mu.Unlock()
		return
	}
	first := s.retryAt.IsZero()
	s.retryAt = time.Now().Add(convergeEvery)
	s.mu.Unlock()

	sub, err := s.db.Subscription()
	if err != nil || !sub.Imported || sub.CreatedAt != fleet.created || sub.Key != fleet.Token() {
		return
	}
	saved := fleet.savedNodes()
	var hint *NodeAddress
	if len(saved) == 1 && strings.HasPrefix(saved[0].EditBase, "0.") {
		hint = &saved[0]
	} else {
		fleet.merge(saved)
	}
	if first {
		if _, local, err := api.cachedBackup(); err == nil {
			fleet.localConfig(local)
		}
	}

	nodes, err := s.db.Nodes()
	if err != nil {
		return
	}

	seeds := make([]NodeAddress, 0, len(nodes)+1)
	for _, n := range nodes {
		seeds = append(seeds, NodeAddress{ID: n.ID, Tag: n.Name, Address: n.Address, Port: n.Port})
		if hint != nil && hint.Port == n.Port && strings.EqualFold(hint.Address, n.Address) {
			hint = nil
		}
	}
	if hint != nil {
		seeds = append(seeds, *hint)
	}
	if len(seeds) == 0 {
		return
	}
	if fleet.discoverSeeds(seeds) {
		if current, _ := s.handler(); current != fleet {
			return
		}
		if !sub.Admin && sub.AdminDenied < 0 {
			s.db.SetAdmin(sub, true)
		}
		api.cache.forget()
		return
	}
	if first && !fleet.hasNodes() {
		fmt.Printf("admin    no source for the network configuration yet\n")
	}
}

func (s *Seat) Peers() []string {
	fleet, _ := s.handler()
	if fleet == nil {
		return nil
	}
	out := []string{}
	for _, n := range fleet.Nodes() {
		out = append(out, n.Address)
	}
	return out
}
