package panel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qwire"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var firstTag = regexp.MustCompile("^[A-Za-z0-9_-]{1,32}$")
var firstDomain = regexp.MustCompile("[.][a-z]{2,}$")

func (s *Seat) WithSetup(client http.Handler, importLink func(string) error) http.Handler {
	if s == nil {
		return client
	}
	a := NewAPI(NewFleet(qdcrypt.Key{}, nil), s.db)
	a.vault = s.vault
	mux := http.NewServeMux()
	mux.HandleFunc("POST /client/api/ssh/verify", a.verifySSH)
	mux.HandleFunc("POST /client/api/ssh/forget", a.forgetSSH)
	mux.HandleFunc("GET /client/api/ssh/saved", a.savedSSH)
	handle := func(w http.ResponseWriter, r *http.Request) {
		if !a.sshCheck.TryLock() {
			sendFail(w, fault.New(fault.Busy, "SSH operation in progress"))
			return
		}
		defer a.sshCheck.Unlock()
		pending, err := s.db.FirstNode()
		if err != nil {
			sendFail(w, fault.New(fault.SSHStorage, "cannot read first installation"))
			return
		}
		switch r.URL.Path {
		case "/client/api/ssh/pending":
			sendOK(w, map[string]any{"domain": pending.Domain, "port": pending.Port, "uid": pending.UID})
			return
		case "/client/api/ssh/discard":
			var body struct{ UID string }
			r.Body = http.MaxBytesReader(w, r.Body, 1024)
			if bindBody(r, &body) != nil || body.UID == "" || body.UID != pending.UID {
				sendFail(w, fault.New(fault.Changed, "installation changed"))
				return
			}
			if s.db.SaveAdminBatch("first", map[string][]byte{"pending": nil}) != nil {
				sendFail(w, fault.New(fault.SSHStorage, "cannot discard installation"))
				return
			}
			sendOK(w, true)
			return
		case "/client/api/ssh/install":
			if pending.UID != "" {
				sendFail(w, fault.New(fault.SSHPending, "check the pending installation"))
				return
			}
			var req sshInstallRequest
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			if bindBody(r, &req) != nil {
				sendFail(w, fault.New(fault.SSHFirst, "invalid first node"))
				return
			}
			pending, err = a.installFirst(r.Context(), s.db, &req)
		case "/client/api/ssh/status":
			var body struct{ UID string }
			r.Body = http.MaxBytesReader(w, r.Body, 1024)
			if bindBody(r, &body) != nil || body.UID == "" || body.UID != pending.UID {
				sendFail(w, fault.New(fault.Changed, "installation changed"))
				return
			}
		}
		if err != nil && (pending.UID == "" || fault.Of(err) != fault.SSHUnknown) {
			sendFail(w, err)
			return
		}
		if err = checkFirst(pending, importLink); err != nil {
			sendFail(w, err)
			return
		}
		sendOK(w, map[string]string{"state": "first"})
	}
	mux.HandleFunc("GET /client/api/ssh/pending", handle)
	for _, path := range []string{"install", "discard", "status"} {
		mux.HandleFunc("POST /client/api/ssh/"+path, handle)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/client/api/ssh/") {
			client.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if sub, err := s.db.Subscription(); err != nil {
			sendFail(w, fault.New(fault.SSHStorage, "cannot read current subscription"))
			return
		} else if sub.Imported {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"success":false,"code":"` + string(fault.AlreadyImported) + `","msg":"subscription already imported"}`))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *API) installFirst(parent context.Context, db *clientstate.DB, req *sshInstallRequest) (pending clientstate.FirstNode, err error) {
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	if !firstDomain.MatchString(domain) || sshAddress(domain, req.QDPort) == "" || !firstTag.MatchString(req.Admin) || !firstTag.MatchString(req.Group) || !firstTag.MatchString(req.Tag) {
		return pending, fault.New(fault.SSHFirst, "invalid domain, port or tag")
	}
	pkg, err := loadInstaller()
	if err != nil {
		return pending, fault.New(fault.SSHInstaller, "installer unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	defer cancel()
	scope := a.fleet.scope()
	client, err := a.loginSSH(ctx, scope, req)
	if err != nil {
		return pending, err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	err = sendInstall(client, pkg, func() (joinPacket, error) {
		var key qdcrypt.Key
		if _, e := rand.Read(key[:]); e != nil {
			return joinPacket{}, fault.New(fault.SSHFirst, "cannot create network key")
		}
		node := netstate.Node{ID: 1, Tag: req.Tag, UID: newUUID(), UUID: newUUID(), Role: netstate.RoleIngress, Address: domain, Port: req.QDPort, Enable: true}
		f := NewFleet(key, nil)
		f.SetToken(newUUID())
		rec := clientstate.FirstNode{Domain: domain, Port: req.QDPort, Admin: req.Admin, UID: node.UID, Token: f.Token(), Key: hex.EncodeToString(key[:]), Address: sshAddress(req.Host, req.Port), From: scope, Scope: f.scope()}
		if ctx.Err() != nil || rec.Token == "" || node.UUID == "" || node.UID == "" || db.BeginFirst(rec) != nil {
			return joinPacket{}, fault.New(fault.SSHStorage, "cannot save first installation")
		}
		pending = rec
		return joinPacket{node: node, bootstrap: node.UID, key: rec.Key, admin: rec.Admin, token: rec.Token, group: req.Group}, nil
	})
	if err != nil && fault.Of(err) == "" {
		err = fault.New(fault.SSHUnknown, "cannot confirm installation")
	}
	return pending, err
}

func checkFirst(rec clientstate.FirstNode, importLink func(string) error) error {
	var key qdcrypt.Key
	if len(rec.Key) != 2*len(key) || rec.UID == "" || rec.Token == "" {
		return fault.New(fault.SSHStorage, "missing first installation")
	}
	if _, err := hex.Decode(key[:], []byte(rec.Key)); err != nil {
		return fault.New(fault.SSHStorage, "invalid installation record")
	}
	wire := qwire.New()
	defer wire.Reset()
	wire.SetToken(rec.Key)
	f := NewFleet(key, wire)
	f.SetToken(rec.Token)
	h := f.inspect(NodeAddress{ID: 1, UID: rec.UID, Address: rec.Domain, Port: rec.Port, Enable: true, Role: string(netstate.RoleIngress)})
	if h.Mismatch || h.Code == fault.Identity || h.Online && h.Network != f.network {
		return fault.New(fault.Identity, "different installation answered")
	}
	if !h.Online || h.Joining || h.PendingUntil != 0 {
		return fault.New(fault.SSHUnknown, "first node not ready")
	}
	link := clientstate.Link{Key: rec.Token, Label: rec.Admin, NetworkKey: rec.Key, Endpoints: []clientstate.Endpoint{{Address: rec.Domain, Port: rec.Port}}}
	return importLink(link.String())
}
