package panel

import (
	"context"
	"encoding/json"
	"github.com/jaywehosl/qd/internal/fault"
	"golang.org/x/crypto/ssh"
	"net/http"
)

type DeviceVault interface {
	Seal(binding string, data []byte) ([]byte, error)
	Unseal(binding string, data []byte) ([]byte, error)
}

var systemVault DeviceVault

type sshSecret struct{ User, Password, PrivateKey string }

func (a *API) dropKey(raw []byte) {
	if d, ok := a.vault.(interface{ Drop([]byte) }); ok && len(raw) > 0 {
		d.Drop(raw)
	}
}

func (a *API) loginSSH(ctx context.Context, scope string, req *sshInstallRequest) (*ssh.Client, error) {
	defer func() { req.Password, req.PrivateKey = "", "" }()
	address := sshAddress(req.Host, req.Port)
	if address == "" || req.Fingerprint == "" || scope != a.fleet.scope() || a.archive == nil {
		return nil, fault.New(fault.SSHChanged, "verify SSH host first")
	}
	pin, err := a.archive.AdminState(scope, "ssh.host/"+address)
	if err != nil || string(pin) != req.Fingerprint {
		return nil, fault.New(fault.SSHChanged, "verify SSH host first")
	}
	name := "ssh.secret/" + address
	binding := sumOf([]byte(address + "\x00" + req.Fingerprint))
	unavailable := fault.New(fault.SSHVault, "cannot access saved SSH credentials")
	var sealed, old []byte
	if req.UseSaved || req.Remember {
		if a.vault == nil || req.UseSaved && req.Remember {
			return nil, unavailable
		}
		old, err = a.archive.AdminState(scope, name)
		if err != nil {
			return nil, unavailable
		}
		if req.UseSaved {
			if len(old) == 0 {
				return nil, unavailable
			}
			raw, e := a.vault.Unseal(binding, old)
			if e != nil {
				return nil, unavailable
			}
			var s sshSecret
			e = json.Unmarshal(raw, &s)
			clear(raw)
			if e != nil {
				return nil, unavailable
			}
			req.User, req.Password, req.PrivateKey = s.User, s.Password, s.PrivateKey
		} else {
			raw, e := json.Marshal(sshSecret{req.User, req.Password, req.PrivateKey})
			if e != nil {
				return nil, unavailable
			}
			sealed, e = a.vault.Seal(binding, raw)
			clear(raw)
			if e != nil || len(sealed) == 0 {
				return nil, unavailable
			}
		}
	}
	c, err := connectSSH(ctx, address, req)
	if err != nil {
		a.dropKey(sealed)
		return nil, err
	}
	if req.Remember {
		if scope != a.fleet.scope() || a.archive.SaveAdminState(scope, name, sealed) != nil {
			c.Close()
			a.dropKey(sealed)
			return nil, unavailable
		}
		a.dropKey(old)
	}
	return c, nil
}

func (a *API) savedSSH(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	db, ok := a.archive.(interface {
		SavedSSH(string) ([]string, error)
	})
	if ok {
		if addrs, err := db.SavedSSH(a.fleet.scope()); err == nil {
			sendOK(w, addrs)
			return
		}
	}
	sendFail(w, fault.New(fault.SSHStorage, "cannot list saved logins"))
}

func (a *API) forgetSSH(w http.ResponseWriter, r *http.Request) {
	var body struct{ Address string }
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if bindBody(r, &body) != nil || body.Address == "" || a.archive == nil {
		sendFail(w, fault.New(fault.SSHTarget, "invalid SSH address"))
		return
	}
	if !a.sshCheck.TryLock() {
		sendFail(w, fault.New(fault.Busy, "SSH operation in progress"))
		return
	}
	defer a.sshCheck.Unlock()
	scope, name := a.fleet.scope(), "ssh.secret/"+body.Address
	old, err := a.archive.AdminState(scope, name)
	if err != nil || a.archive.SaveAdminBatch(scope, map[string][]byte{name: nil}) != nil {
		sendFail(w, fault.New(fault.SSHStorage, "cannot forget saved login"))
		return
	}
	a.dropKey(old)
	sendOK(w, true)
}
