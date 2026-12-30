package panel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/store"
	"golang.org/x/crypto/ssh"
)

const removeCommand = sshRoot + `
unit=/etc/systemd/system/qd-node.service
bin=/opt/qd/qd-node
IFS= read -r proof || exit 81
verify(){
 for p in /etc/qd /opt/qd /var/lib/qd /etc/qd/node.conf /var/lib/qd/node.db /var/lib/qd/node.db.self "$unit" "$bin"; do
   [ -e "$p" ] && [ ! -L "$p" ] || return 1
 done
 [ -r /proc/self/mountinfo ] || return 1
 while read -r a b c d path rest; do
   case "$path" in /etc/qd|/etc/qd/*|/opt/qd|/opt/qd/*|/var/lib/qd|/var/lib/qd/*) return 1;; esac
 done </proc/self/mountinfo
 [ ! -e /etc/systemd/system/qd-node.service.d ] || return 1
 grep -Fxq "ExecStart=/opt/qd/qd-node -config /etc/qd/node.conf" "$unit" || return 1
 printf "%s\n" "$proof" | "$bin" -check-retired >/dev/null 2>&1
}
verify || exit 81
systemctl stop qd-node.service >/dev/null || exit 82
state=$(systemctl show qd-node.service -p ActiveState --value) || exit 82
[ "$state" = inactive ] || exit 82
verify || exit 82
systemctl disable qd-node.service >/dev/null || exit 82
rm -f -- "$unit" || exit 82
systemctl daemon-reload >/dev/null || exit 82
rm -f -- /etc/systemd/journald.conf.d/qd.conf /etc/sysctl.d/99-qd.conf /etc/letsencrypt/renewal-hooks/deploy/qd-node.sh || exit 82
rm -rf -- /opt/qd /etc/qd /var/lib/qd || exit 82
for p in "$unit" /opt/qd /etc/qd /var/lib/qd; do [ ! -e "$p" ] || exit 82; done
echo QD-REMOVED
'`

type removedSite struct {
	Unverified bool   `json:"unverified,omitempty"`
	ID         int    `json:"id"`
	UID        string `json:"uid"`
	Tag        string `json:"tag"`
	Receipt    string `json:"receipt"`
	Domain     string `json:"domain"`
	Port       int    `json:"port"`
}

func (r editReceipt) removalReady() bool {
	return r.removalRecorded() && r.Removed.State == store.Confirmed
}

func (r editReceipt) removalRecorded() bool {
	if r.Cleaned || r.Draft || r.ID == "" || r.Action != "nodes.delete" || r.Removed == nil || len(r.Nodes) == 0 {
		return false
	}
	n := r.Removed
	if n.ID <= 0 || n.UID == "" || n.NewAddress == "" || n.NewPort < 1 || n.NewPort > 65535 || n.State != store.Confirmed && n.State != "unknown" {
		return false
	}
	for _, n := range r.Nodes {
		if n.State != store.Confirmed {
			return false
		}
	}
	return true
}

func (a *API) removalAllowed(r editReceipt) bool {
	return r.removalReady() && a.removedAddressFree(r.Removed)
}

func (a *API) removedAddressFree(removed *editNode) bool {
	for _, n := range a.fleet.Nodes() {
		if n.UID == removed.UID || strings.EqualFold(n.Address, removed.NewAddress) && n.Port == removed.NewPort {
			return false
		}
	}
	return true
}

func (a *API) removedSSH(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	log, err := a.editLog()
	if err != nil {
		sendFail(w, fault.New(fault.SSHStorage, "cannot read removal history"))
		return
	}
	out := []removedSite{}
	for _, entry := range log {
		if entry.removalRecorded() && a.removedAddressFree(entry.Removed) {
			n := entry.Removed
			out = append(out, removedSite{ID: n.ID, UID: n.UID, Tag: n.Tag, Domain: n.NewAddress, Port: n.NewPort, Receipt: entry.ID, Unverified: n.State != store.Confirmed})
		}
	}
	sendOK(w, out)
}

func (a *API) checkRetirement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req removedSite
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	denied := fault.New(fault.SSHRemoval, "unknown or superseded removal")
	if bindBody(r, &req) != nil || req.Receipt == "" || req.UID == "" || req.ID <= 0 {
		sendFail(w, denied)
		return
	}
	if !a.transfer.TryLock() {
		sendFail(w, fault.New(fault.Busy, "another operation is in progress"))
		return
	}
	defer a.transfer.Unlock()
	log, err := a.editLog()
	if err != nil {
		sendFail(w, fault.New(fault.SSHStorage, "cannot read removal history"))
		return
	}
	for i := range log {
		entry := &log[i]
		if entry.ID != req.Receipt || !entry.removalRecorded() {
			continue
		}
		n := entry.Removed
		if n.ID != req.ID || n.UID != req.UID || n.NewAddress != req.Domain || n.NewPort != req.Port || !a.removedAddressFree(n) {
			break
		}
		addr := NodeAddress{ID: n.ID, UID: n.UID, Tag: n.Tag, Address: n.NewAddress, Port: n.NewPort}
		if err := a.fleet.retirementStatus(addr, entry.ID); err != nil {
			sendFail(w, err)
			return
		}
		if !a.removedAddressFree(n) || r.Context().Err() != nil {
			break
		}
		if n.State != store.Confirmed {
			n.State = store.Confirmed
			entry.Unread = true
			if err := a.saveEdits(log, map[string][]byte{}); err != nil {
				sendFail(w, fault.New(fault.SSHStorage, "cannot record retirement"))
				return
			}
		}
		sendOK(w, map[string]string{"state": store.Confirmed})
		return
	}
	sendFail(w, denied)
}

func (a *API) removeSSH(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req sshInstallRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	denied := fault.New(fault.SSHRemoval, "removal is not confirmed for this installation")
	if bindBody(r, &req) != nil || req.Receipt == "" || req.Domain == "" || req.ID <= 0 || req.UID == "" || a.archive == nil {
		sendFail(w, denied)
		return
	}
	if !a.sshCheck.TryLock() {
		sendFail(w, fault.New(fault.Busy, "SSH operation in progress"))
		return
	}
	defer a.sshCheck.Unlock()
	if !a.transfer.TryLock() {
		sendFail(w, fault.New(fault.Busy, "another operation is in progress"))
		return
	}
	defer a.transfer.Unlock()
	log, err := a.editLog()
	if err != nil {
		sendFail(w, denied)
		return
	}
	var entry *editReceipt
	for i := range log {
		if log[i].ID == req.Receipt && a.removalAllowed(log[i]) {
			entry = &log[i]
			break
		}
	}
	if entry == nil || entry.Removed.UID != req.UID || entry.Removed.ID != req.ID || entry.Removed.NewAddress != req.Domain {
		sendFail(w, denied)
		return
	}
	scope := a.fleet.scope()
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	go func() {
		select {
		case <-a.fleet.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	c, err := a.loginSSH(ctx, scope, &req)
	if err != nil {
		sendFail(w, err)
		return
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if scope != a.fleet.scope() || ctx.Err() != nil || !a.removalAllowed(*entry) {
		sendFail(w, denied)
		return
	}
	proof, _ := json.Marshal(map[string]any{"id": req.ID, "uid": req.UID, "ref": entry.ID, "network": a.fleet.network})
	if err = sendRemoval(c, proof); err != nil {
		sendFail(w, err)
		return
	}
	entry.Cleaned = true
	if a.saveEdits(log, map[string][]byte{"ssh.install/" + req.UID: nil}) != nil {
		sendFail(w, fault.New(fault.SSHStorage, "cannot record removal"))
		return
	}
	sendOK(w, map[string]string{"state": "removed"})
}

func sendRemoval(c *ssh.Client, proof []byte) error {
	s, err := c.NewSession()
	if err != nil {
		return fault.New(fault.SSHHandshake, "cannot open SSH session")
	}
	defer s.Close()
	s.Stdin = strings.NewReader(string(proof) + "\n")
	out, err := s.Output(removeCommand)
	if err == nil && string(out) == "QD-REMOVED\n" {
		return nil
	}
	var status *ssh.ExitError
	if errors.As(err, &status) {
		switch status.ExitStatus() {
		case 81:
			return fault.New(fault.SSHRemoval, "server did not confirm retirement")
		case 71, 72, 73, 126, 127:
			return sshExit(err)
		}
	}
	return fault.New(fault.SSHCleanup, "removal may be incomplete")
}
