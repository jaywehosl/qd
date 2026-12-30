package netstate

import (
	"errors"
	"net"
	"strconv"
	"strings"
)

type Role string

const (
	RoleIngress Role = "ingress"
	RoleEgress  Role = "egress"
)

var (
	ErrNoSuchNode  = errors.New("netstate: no such node")
	ErrNodeOff     = errors.New("netstate: node is disabled")
	ErrUnknownRole = errors.New("netstate: unknown role")
)

type Node struct {
	UID     string `json:"uid,omitempty"`
	ID      int    `json:"id"`
	Tag     string `json:"tag"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	Role    Role   `json:"role"`
	Enable  bool   `json:"enable"`
	UUID    string `json:"uuid,omitempty"`

	DNSPrimary   string `json:"dnsPrimary"`
	DNSSecondary string `json:"dnsSecondary"`

	Authority string `json:"authority"`
	CertPath  string `json:"certPath"`
	KeyPath   string `json:"keyPath"`

	NATSlot int `json:"natSlot"`
}

const NATSlots = 32

func (n Node) TLSAuthority() string {
	host := n.Authority
	if host == "" {
		host = n.Address
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(n.Port))
}

func (n Node) Shared() Node {
	n.Address = strings.ToLower(n.Address)
	n.Authority = n.TLSAuthority()
	n.CertPath, n.KeyPath = "", ""
	return n
}

type Entrypoint struct {
	UID    string `json:"uid,omitempty"`
	ID     int    `json:"id"`
	NodeID int    `json:"nodeId"`
	Port   int    `json:"port"`
	Remark string `json:"remark"`
	Enable bool   `json:"enable"`
}

type Group struct {
	UID           string `json:"uid,omitempty"`
	ID            int    `json:"id"`
	Tag           string `json:"tag"`
	AllowExit     bool   `json:"allowExit"`
	AllowDev      bool   `json:"allowDev"`
	AllowCore     bool   `json:"allowCore"`
	DeviceLimit   int    `json:"deviceLimit"`
	EntrypointIDs []int  `json:"entrypointIds"`
}

type Client struct {
	UID         string `json:"uid,omitempty"`
	ID          int    `json:"id"`
	Tag         string `json:"tag"`
	UUID        string `json:"uuid"`
	GroupID     int    `json:"groupId"`
	Enable      bool   `json:"enable"`
	ExpiryAt    int64  `json:"expiryAt"`
	Comment     string `json:"comment"`
	Admin       bool   `json:"admin"`
	DeviceLimit int    `json:"deviceLimit"`
	AllowExit   int    `json:"allowExit"`
	CreatedAt   int64  `json:"createdAt"`
}

type State struct {
	Nodes       []Node
	Entrypoints []Entrypoint
	Groups      []Group
	Clients     []Client
}

func Maintenance(op string) bool {
	switch op {
	case "restart", "sessions.reset", "exits.forget", "addresses.forget", "dns.flush", "dns.lists.refresh":
		return true
	}
	return false
}

const (
	ExitInherit = 0
	ExitAllow   = 1
	ExitDeny    = 2
)

func (c Client) MayExit(g *Group) bool {
	switch c.AllowExit {
	case ExitAllow:
		return true
	case ExitDeny:
		return false
	}
	return g != nil && g.AllowExit
}
