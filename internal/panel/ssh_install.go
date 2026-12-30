package panel

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/store"
	"github.com/jaywehosl/qd/internal/update"
	"github.com/jaywehosl/qd/web"
	"golang.org/x/crypto/ssh"
)

type sshInstallRequest struct {
	rowRef
	Remember                           bool
	UseSaved                           bool
	Domain, Admin, Group, Tag, Receipt string
	QDPort                             int
	Host                               string
	Port                               int
	Fingerprint                        string
	User                               string
	Password                           string
	PrivateKey                         string
}

type installer struct {
	script, binary []byte
	version        string
}

var releaseName = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([-+][a-zA-Z0-9._-]+)?$`)

func loadInstaller() (installer, error) {
	var pkg installer
	files, err := web.FS()
	if err != nil {
		return pkg, err
	}
	pkg.script, err = fs.ReadFile(files, "install-node.sh")
	if err != nil || len(pkg.script) == 0 {
		return pkg, errors.New("installer unavailable")
	}
	pkg.binary, err = fs.ReadFile(files, "qd-node.gz")
	if err == nil && len(pkg.binary) > 0 {
		return pkg, nil
	}
	if !errors.Is(err, fs.ErrNotExist) || !releaseName.MatchString(update.Version) {
		return pkg, errors.New("missing node binary or release tag")
	}
	pkg.version = update.Version
	return pkg, nil
}

func (req *sshInstallRequest) auth() (ssh.AuthMethod, error) {
	if req.User == "" || len(req.User) > 128 || strings.ContainsFunc(req.User, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) }) {
		return nil, fault.New(fault.SSHLogin, "invalid SSH username")
	}
	if req.PrivateKey == "" {
		if req.Password == "" {
			return nil, fault.New(fault.SSHLogin, "missing SSH password")
		}
		return ssh.Password(req.Password), nil
	}
	raw := []byte(strings.TrimSpace(req.PrivateKey) + "\n")
	defer clear(raw)
	var signer ssh.Signer
	var err error
	if req.Password != "" {
		passphrase := []byte(req.Password)
		signer, err = ssh.ParsePrivateKeyWithPassphrase(raw, passphrase)
		clear(passphrase)
	} else {
		signer, err = ssh.ParsePrivateKey(raw)
	}
	if err != nil {
		return nil, fault.New(fault.SSHKey, "cannot open SSH private key")
	}
	return ssh.PublicKeys(signer), nil
}

func connectSSH(ctx context.Context, address string, req *sshInstallRequest) (*ssh.Client, error) {
	auth, err := req.auth()
	if err != nil {
		return nil, err
	}
	cfg := ssh.ClientConfig{
		User: req.User, Auth: []ssh.AuthMethod{auth}, HostKeyAlgorithms: sshHostAlgorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != req.Fingerprint {
				return fault.New(fault.SSHChanged, "SSH host key changed")
			}
			return nil
		},
	}
	req.Password, req.PrivateKey = "", ""
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fault.New(fault.SSHHandshake, "cannot connect to SSH")
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	c, chans, requests, err := ssh.NewClientConn(conn, address, &cfg)
	if err != nil {
		conn.Close()
		if fault.Of(err) == fault.SSHChanged {
			return nil, fault.New(fault.SSHChanged, "SSH host key changed")
		}
		return nil, fault.New(fault.SSHLogin, "SSH login failed")
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	return ssh.NewClient(c, chans, requests), nil
}

const sshRoot = `if [ "$(id -u)" != 0 ]; then
  command -v sudo >/dev/null && sudo -n true || exit 73
  set -- sudo -n --
else
  set --
fi
exec "$@" bash -c '
set -euo pipefail
umask 077
[ "$(id -u)" = 0 ] || exit 73
[ "$(uname -s)" = Linux ] && [ "$(uname -m)" = x86_64 ] && [ -d /run/systemd/system ] || exit 71
for cmd in systemctl flock gzip mktemp; do command -v "$cmd" >/dev/null || exit 71; done
exec 9>/run/qd-node-install.lock
flock -n 9 || exit 72
`

const deployCommand = sshRoot + `
for path in /opt/qd /etc/qd /var/lib/qd /etc/systemd/system/qd-node.service; do
    if [ -e "$path" ] || [ -L "$path" ]; then exit 70; fi
done
state=$(systemctl show qd-node.service -p LoadState --value) || [ "$state" = not-found ] || exit 71
[ "$state" = not-found ] || exit 70
dir=$(mktemp -d /var/tmp/qd-install.XXXXXXXX)
trap "rm -f -- $dir/install.sh $dir/qd-node-linux-amd64; rmdir -- $dir" EXIT
echo QD-READY
readline(){ IFS= read -r "$1"; }
readline version
readline tag
readline role
readline domain
readline port
readline id
readline slot
readline admin
readline bootstrap
readline group
readline network
readline uuid
readline token
IFS= read -r -d "" script || exit 74
printf "%s" "$script" >"$dir/install.sh"
if [ -z "$version" ]; then
    gzip -dc >"$dir/qd-node-linux-amd64" || exit 74
    set -- --from "$dir"
else
    set -- --version "$version"
fi
printf "%s\n" "$network" "$uuid" "$token" |
    QD_SSH_BOOTSTRAP="$bootstrap" QD_SSH_GROUP="$group" bash "$dir/install.sh" --mode install --yes --tag "$tag" --role "$role" --domain "$domain" --port "$port" --node-id "$id" --nat-slot "$slot" --admin "$admin" --group "$group" "$@" >/dev/null
'`

func sshExit(err error) error {
	var exit *ssh.ExitError
	if !errors.As(err, &exit) {
		return fault.New(fault.SSHUnknown, "SSH installation outcome unknown")
	}
	switch exit.ExitStatus() {
	case 70:
		return fault.New(fault.SSHExists, "qd already present")
	case 71, 126, 127:
		return fault.New(fault.SSHSystem, "unsupported host")
	case 72:
		return fault.New(fault.Busy, "installation in progress")
	case 73:
		return fault.New(fault.SSHRoot, "root privileges required")
	case 74:
		return fault.New(fault.SSHInstaller, "incomplete installation package")
	case 75:
		return fault.New(fault.SSHDomain, "domain check failed")
	case 76:
		return fault.New(fault.SSHPorts, "port check failed")
	case 77:
		return fault.New(fault.SSHRelease, "node package unavailable")
	case 78:
		return fault.New(fault.SSHCert, "certificate request failed")
	case 79:
		return fault.New(fault.SSHDatabase, "cannot initialize node database")
	case 80:
		return fault.New(fault.SSHService, "service did not start or did not pass its health check")
	}
	return fault.New(fault.SSHInstall, "installation failed")
}

type joinPacket struct {
	node                         netstate.Node
	admin, bootstrap, key, token string
	group                        string
}

func sendInstall(client *ssh.Client, pkg installer, start func() (joinPacket, error)) error {
	session, err := client.NewSession()
	if err != nil {
		return fault.New(fault.SSHHandshake, "cannot open SSH session")
	}
	defer session.Close()
	in, err := session.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := session.StdoutPipe()
	if err != nil {
		return err
	}
	session.Stderr = io.Discard
	if err = session.Start(deployCommand); err != nil {
		return fault.New(fault.SSHHandshake, "cannot start installer")
	}
	var banner [9]byte
	if _, err = io.ReadFull(out, banner[:]); err != nil {
		return sshExit(session.Wait())
	}
	if string(banner[:]) != "QD-READY\n" {
		return fault.New(fault.SSHSystem, "unexpected remote output")
	}
	data, err := start()
	if err != nil {
		return err
	}
	n := data.node
	_, err = fmt.Fprintf(in, "%s\n%s\n%s\n%s\n%d\n%d\n%d\n%s\n%s\n%s\n%s\n%s\n%s\n", pkg.version, n.Tag, n.Role, n.Address, n.Port, n.ID, n.NATSlot, data.admin, data.bootstrap, data.group, data.key, n.UUID, data.token)
	if err == nil {
		_, err = in.Write(pkg.script)
	}
	if err == nil {
		_, err = in.Write([]byte{0})
	}
	if err == nil && len(pkg.binary) > 0 {
		_, err = in.Write(pkg.binary)
	}
	in.Close()
	if err != nil {
		return fault.New(fault.SSHUnknown, "connection lost while sending installation")
	}
	io.Copy(io.Discard, out)
	if err = session.Wait(); err != nil {
		return sshExit(err)
	}
	return nil
}

func installField(s string) bool {
	return s != "" && utf8.RuneCountInString(s) <= 64 && !strings.ContainsFunc(s, unicode.IsControl)
}

func (a *API) verifyInstallRef(ref rowRef) error {
	health := a.fleet.Health()
	if err := membershipError(health); err != nil {
		return err
	}
	var source, target bool
	for _, h := range health {
		if h.ID == ref.ID {
			if h.EditBase != ref.EditBase || h.UID != ref.UID {
				return fault.New(fault.Changed, "network changed before installation")
			}
			if h.Online {
				return fault.New(fault.SSHExists, "qd already answers on the target")
			}
			target = true
			continue
		}
		if h.RestoreSplit || h.PendingUntil != 0 || h.Mismatch || h.Busy != "" {
			return fault.New(fault.Diverged, "resolve outstanding changes before deploying")
		}
		if h.Online {
			if h.Network != a.fleet.network || h.stamp().EditBase() != ref.EditBase {
				return fault.New(fault.Changed, "network changed before installation")
			}
			source = true
		}
	}
	if !target || !source {
		return fault.New(fault.SSHTarget, "cannot verify a source and target")
	}
	return nil
}

func (a *API) prepareInstall(ctx context.Context, scope string, ref rowRef) (joinPacket, error) {
	var data joinPacket
	a.transfer.Lock()
	defer a.transfer.Unlock()
	if ctx.Err() != nil {
		return data, fault.New(fault.Access, "installation cancelled")
	}
	if err := a.verifyInstallRef(ref); err != nil {
		return data, err
	}
	raw, err := a.fleet.Read("panel.view", nil)
	if err != nil {
		return data, err
	}
	var view store.PanelView
	if json.Unmarshal(raw, &view) != nil || view.EditBase != ref.EditBase {
		return data, fault.New(fault.Changed, "configuration changed")
	}
	n := view.Node(ref.ID)
	if n == nil || n.UID != ref.UID || n.NATSlot < 0 || n.NATSlot >= netstate.NATSlots || !n.Enable ||
		!installField(n.Tag) || !installField(n.UUID) || n.Port < 1 || n.Port > 65535 ||
		n.Role != netstate.RoleIngress && n.Role != netstate.RoleEgress ||
		!strings.Contains(n.Address, ".") || net.ParseIP(n.Address) != nil || sshAddress(n.Address, n.Port) == "" || strings.TrimSpace(n.Address) != n.Address {
		return data, fault.New(fault.SSHTarget, "invalid installation target")
	}
	token := a.fleet.Token()
	for _, c := range view.Clients {
		if c.UUID == token && c.Admin && c.Enable && (c.ExpiryAt == 0 || c.ExpiryAt > time.Now().UnixMilli()) {
			data.admin = c.Tag
			break
		}
	}
	if ctx.Err() != nil || scope != a.fleet.scope() || !installField(data.admin) || !installField(token) {
		return data, fault.New(fault.Access, "administrator changed")
	}
	data.node, data.bootstrap, data.token, data.key = *n, newUUID(), token, hex.EncodeToString(a.fleet.key[:])
	if data.bootstrap == "" || a.archive.SaveAdminState(scope, "ssh.install/"+ref.UID, []byte(data.bootstrap)) != nil {
		return joinPacket{}, fault.New(fault.SSHStorage, "cannot record installation identity")
	}
	return data, nil
}

func (a *API) checkInstall(ref rowRef) (string, error) {
	if a.archive == nil || ref.ID <= 0 || ref.UID == "" {
		return "", fault.New(fault.SSHTarget, "missing node identity")
	}
	pending, err := a.archive.AdminState(a.fleet.scope(), "ssh.install/"+ref.UID)
	if err != nil {
		return "", fault.New(fault.SSHStorage, "cannot read installation identity")
	}
	for _, n := range a.fleet.Nodes() {
		if n.ID != ref.ID || n.UID != ref.UID {
			continue
		}
		if len(pending) == 0 {
			return "none", nil
		}
		h := a.fleet.inspect(n)
		if !h.Online {
			if h.Code == fault.Identity {
				return "", fault.New(fault.Identity, "different node answered")
			}
			return "unknown", nil
		}
		if h.PendingUntil != 0 {
			return "", fault.New(fault.Awaiting, "restore pending")
		}
		if h.Joining && h.ObservedUID == string(pending) {
			return "joining", nil
		}
		if !h.Mismatch && h.Network == a.fleet.network && h.UID == ref.UID {
			return "active", nil
		}
		return "", fault.New(fault.Identity, "different installation answered")
	}
	return "", fault.New(fault.Changed, "target was removed or replaced")
}

func (a *API) confirmInstall(ctx context.Context, ref rowRef, installErr error) (string, error) {
	state, err := a.checkInstall(ref)
	if err != nil || state != "unknown" || (installErr != nil && fault.Of(installErr) != fault.SSHUnknown) {
		return state, err
	}
	select {
	case <-ctx.Done():
		return state, nil
	case <-time.After(settleStep):
		return a.checkInstall(ref)
	}
}

func (a *API) installStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var ref rowRef
	if bindBody(r, &ref) != nil {
		sendFail(w, fault.New(fault.SSHTarget, "invalid installation reference"))
		return
	}
	state, err := a.checkInstall(ref)
	if err != nil {
		sendFail(w, err)
		return
	}
	sendOK(w, map[string]string{"state": state})
}

func (a *API) installSSH(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req sshInstallRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := bindBody(r, &req); err != nil || req.ID <= 0 || req.UID == "" || req.EditBase == "" {
		sendFail(w, fault.New(fault.SSHTarget, "invalid installation request"))
		return
	}
	if !a.sshCheck.TryLock() {
		sendFail(w, fault.New(fault.Busy, "SSH operation in progress"))
		return
	}
	defer a.sshCheck.Unlock()
	if a.archive == nil {
		sendFail(w, fault.New(fault.SSHStorage, "local storage unavailable"))
		return
	}
	scope := a.fleet.scope()
	pkg, err := loadInstaller()
	if err != nil {
		sendFail(w, fault.New(fault.SSHInstaller, "installer unavailable"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	go func() {
		select {
		case <-a.fleet.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := a.verifyInstallRef(req.rowRef); err != nil {
		sendFail(w, err)
		return
	}
	client, err := a.loginSSH(ctx, scope, &req)
	if err != nil {
		sendFail(w, err)
		return
	}
	stop := context.AfterFunc(ctx, func() { client.Close() })
	started := false
	err = sendInstall(client, pkg, func() (joinPacket, error) {
		data, e := a.prepareInstall(ctx, scope, req.rowRef)
		started = e == nil
		return data, e
	})
	stop()
	client.Close()
	if !started {
		if fault.Of(err) == "" {
			err = fault.New(fault.SSHHandshake, "cannot open installation session")
		}
		sendFail(w, err)
		return
	}
	state, checkErr := a.confirmInstall(ctx, req.rowRef, err)
	if checkErr != nil {
		sendFail(w, checkErr)
		return
	}
	if state != "joining" && state != "active" {
		if err == nil {
			err = fault.New(fault.SSHUnknown, "waiting for qd confirmation")
		}
		sendFail(w, err)
		return
	}
	sendOK(w, map[string]string{"state": state})
}
