package fault

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
)

type Code string

func (c Code) Client() bool {
	return c.matches('C')
}

func (c Code) Admin() bool {
	return c.matches('A')
}

func (c Code) matches(prefix byte) bool {
	return len(c) == 4 && c[0] == prefix && c[1] >= '0' && c[1] <= '9' && c[2] >= '0' && c[2] <= '9' && c[3] >= '0' && c[3] <= '9'
}

const (
	Connect         Code = "C100"
	NoRoute         Code = "C101"
	Unreachable     Code = "C102"
	Refused         Code = "C103"
	Certificate     Code = "C104"
	Resolve         Code = "C105"
	Relay           Code = "C106"
	Expired         Code = "C201"
	Disabled        Code = "C202"
	Blocked         Code = "C203"
	DeviceLimit     Code = "C204"
	Outdated        Code = "C205"
	Subscription    Code = "C206"
	NoExit          Code = "C207"
	NoEntry         Code = "C208"
	Restoring       Code = "C209"
	Disagreement    Code = "C210"
	Stale           Code = "C211"
	InvalidLink     Code = "C212"
	AlreadyImported Code = "C213"
	InvalidRoutes   Code = "C214"
	Update          Code = "C301"
	Reverted        Code = "C302"
	Driver          Code = "C401"
	Tunnel          Code = "C402"
	DNSPort         Code = "C403"

	Admin        Code = "A100"
	Offline      Code = "A101"
	Rejected     Code = "A102"
	Diverged     Code = "A103"
	Busy         Code = "A104"
	Access       Code = "A105"
	Changed      Code = "A106"
	Partial      Code = "A107"
	Identity     Code = "A108"
	Awaiting     Code = "A109"
	Joining      Code = "A110"
	WrongNode    Code = "A111"
	Retired      Code = "A112"
	Excluded     Code = "A113"
	Membership   Code = "A114"
	OwnAccess    Code = "A201"
	ExitEntry    Code = "A202"
	NoSlot       Code = "A203"
	ECH          Code = "A204"
	Version      Code = "A205"
	EmptyDNS     Code = "A206"
	BadAddress   Code = "A207"
	DuplicateDNS Code = "A208"
	Settings     Code = "A209"
	DNSRange     Code = "A210"
	StreamRange  Code = "A211"
	ConnRange    Code = "A212"
	IdleRange    Code = "A213"
	MissingDNS   Code = "A214"
	MissingPool  Code = "A215"
	Restart      Code = "A301"
	Backup       Code = "A302"
	NoReply      Code = "A303"
	Checksum     Code = "A304"
	OtherNetwork Code = "A305"
	Preview      Code = "A306"
	Receipt      Code = "A307"
	LocalCopy    Code = "A308"
	Unconfirmed  Code = "A309"
	SyncSource   Code = "A310"
	Selection    Code = "A311"
	SSHAddress   Code = "A401"
	SSHHandshake Code = "A402"
	SSHChanged   Code = "A403"
	SSHStorage   Code = "A404"
	SSHLogin     Code = "A405"
	SSHKey       Code = "A406"
	SSHExists    Code = "A407"
	SSHSystem    Code = "A408"
	SSHRoot      Code = "A409"
	SSHInstaller Code = "A410"
	SSHInstall   Code = "A411"
	SSHUnknown   Code = "A412"
	SSHTarget    Code = "A413"
	SSHDomain    Code = "A414"
	SSHPorts     Code = "A415"
	SSHRelease   Code = "A416"
	SSHCert      Code = "A417"
	SSHDatabase  Code = "A418"
	SSHService   Code = "A419"
	SSHVault     Code = "A420"
	SSHRemoval   Code = "A421"
	SSHCleanup   Code = "A422"
	SSHFirst     Code = "A423"
	SSHPending   Code = "A424"
)

type coded struct {
	code    Code
	cause   error
	subject string
}

func (e *coded) Error() string { return e.cause.Error() }
func (e *coded) Unwrap() error { return e.cause }

func Wrap(code Code, err error) error {
	if err == nil || code == "" {
		return err
	}
	return &coded{code: code, cause: err}
}

func New(code Code, message string) error { return Wrap(code, errors.New(message)) }
func Errorf(code Code, format string, args ...any) error {
	return Wrap(code, fmt.Errorf(format, args...))
}

func Of(err error) Code {
	var c *coded
	if errors.As(err, &c) {
		return c.code
	}
	return ""
}

func WithSubject(err error, value string) error {
	if err == nil || value == "" {
		return err
	}
	return &coded{code: Of(err), cause: err, subject: value}
}

func Subject(err error) string {
	var c *coded
	if errors.As(err, &c) {
		return c.subject
	}
	return ""
}

func Fallback(err error, code Code) error {
	if Of(err) != "" {
		return err
	}
	return Wrap(code, err)
}

var routes = []error{syscall.ENETDOWN, syscall.ENETUNREACH, syscall.EHOSTUNREACH}
var ports = []error{syscall.EADDRINUSE}

func DNS(err error) error {
	for _, port := range ports {
		if errors.Is(err, port) {
			return Wrap(DNSPort, err)
		}
	}
	return err
}

func Connection(err error) Code {
	if err == nil {
		return ""
	}
	if code := Of(err); code != "" {
		return code
	}
	var dns *net.DNSError
	var verify *tls.CertificateVerificationError
	var invalid x509.CertificateInvalidError
	var unknown x509.UnknownAuthorityError
	var name x509.HostnameError
	var network net.Error
	switch {
	case errors.As(err, &verify), errors.As(err, &invalid), errors.As(err, &unknown), errors.As(err, &name):
		return Certificate
	case errors.As(err, &dns):
		return Resolve
	}
	for _, route := range routes {
		if errors.Is(err, route) {
			return NoRoute
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return Unreachable
	}
	return Connect
}

type attempts struct {
	errors    []error
	separator string
}

func (a *attempts) Error() string {
	parts := make([]string, len(a.errors))
	for i, e := range a.errors {
		parts[i] = e.Error()
	}
	return strings.Join(parts, a.separator)
}

func (a *attempts) Unwrap() []error { return a.errors }

func Attempts(failures []error, separator string) error {
	if len(failures) == 0 {
		return nil
	}
	common := Connection(failures[0])
	for _, err := range failures[1:] {
		if Connection(err) != common {
			common = Unreachable
			break
		}
	}
	if common == Connect {
		common = Unreachable
	}
	return Wrap(common, &attempts{failures, separator})
}
