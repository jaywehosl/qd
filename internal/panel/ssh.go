package panel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"golang.org/x/crypto/ssh"
)

type sshIdentity struct {
	CanSave     bool   `json:"canSave"`
	Stored      bool   `json:"stored"`
	Address     string `json:"address"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	Saved       string `json:"saved"`
}

func sshAddress(host string, port int) string {
	host = strings.TrimSpace(host)
	if port < 1 || port > 65535 || host == "" || len(host) > 254 {
		return ""
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		ip, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !ip.Is6() {
			return ""
		}
		host = ip.String()
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
			return ""
		}
		host = ip.Unmap().String()
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if len(host) > 253 {
			return ""
		}
		for _, label := range strings.Split(host, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return ""
			}
			for _, c := range label {
				if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
					return ""
				}
			}
		}
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

var sshHostAlgorithms = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}

func readSSHIdentity(ctx context.Context, address string) (sshIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return sshIdentity{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	observed := make(chan sshIdentity, 1)
	cfg := ssh.ClientConfig{
		HostKeyAlgorithms: sshHostAlgorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			observed <- sshIdentity{Address: address, Algorithm: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}
			return errors.New("host key received")
		},
	}
	client, _, _, err := ssh.NewClientConn(conn, address, &cfg)
	if err == nil {
		client.Close()
		return sshIdentity{}, errors.New("unexpected SSH authentication")
	}
	select {
	case identity := <-observed:
		return identity, ctx.Err()
	default:
		return sshIdentity{}, err
	}
}

func (a *API) verifySSH(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Host     string
		Port     int
		Confirm  string
		Previous string
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	err := bindBody(r, &body)
	address := sshAddress(body.Host, body.Port)
	if err != nil || address == "" {
		sendFail(w, fault.New(fault.SSHAddress, "invalid SSH address"))
		return
	}
	if !a.sshCheck.TryLock() {
		sendFail(w, fault.New(fault.Busy, "SSH verification in progress"))
		return
	}
	defer a.sshCheck.Unlock()
	if a.archive == nil {
		sendFail(w, fault.New(fault.SSHStorage, "local storage unavailable"))
		return
	}
	scope, name := a.fleet.scope(), "ssh.host/"+address
	saved, err := a.archive.AdminState(scope, name)
	if err != nil {
		sendFail(w, fault.New(fault.SSHStorage, "cannot read SSH host key"))
		return
	}
	key, err := readSSHIdentity(r.Context(), address)
	if err != nil {
		sendFail(w, fault.New(fault.SSHHandshake, "cannot verify SSH host key"))
		return
	}
	key.Saved = string(saved)
	if body.Confirm != "" {
		if body.Confirm != key.Fingerprint || body.Previous != key.Saved || scope != a.fleet.scope() {
			sendFail(w, fault.New(fault.SSHChanged, "SSH host key changed during verification"))
			return
		}
		batch := map[string][]byte{name: []byte(key.Fingerprint)}
		var old []byte
		if key.Fingerprint != key.Saved {
			old, _ = a.archive.AdminState(scope, "ssh.secret/"+address)
			batch["ssh.secret/"+address] = nil
		}
		if err := a.archive.SaveAdminBatch(scope, batch); err != nil {
			sendFail(w, fault.New(fault.SSHStorage, "cannot save SSH host key"))
			return
		}
		a.dropKey(old)
		key.Saved = key.Fingerprint
	}
	key.CanSave = a.vault != nil
	if key.Saved == key.Fingerprint {
		raw, _ := a.archive.AdminState(scope, "ssh.secret/"+address)
		key.Stored = len(raw) > 0
	}
	sendOK(w, key)
}
