package clientstate

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/qdcrypt"
)

const linkScheme = "qd"

type Endpoint struct {
	Address string
	Port    int
}

type Link struct {
	Key        string
	Label      string
	NetworkKey string
	Endpoints  []Endpoint
}

var errNotALink = fault.New(fault.InvalidLink, "that is not a qd:// link")
var ErrSubscribed = fault.New(fault.AlreadyImported, "a subscription is already in use: reset the client before adding another one")

type FirstNode struct {
	Domain, Admin, Key, Token, UID, Address, From, Scope string
	Port                                                 int
}

func (d *DB) BeginFirst(n FirstNode) error {
	raw, err := json.Marshal(n)
	if err != nil {
		return err
	}
	r, err := d.sql.Exec("INSERT INTO admin_state(scope,name,data) SELECT 'first','pending',? WHERE NOT EXISTS (SELECT 1 FROM subscription WHERE id=1 AND key<>'')", raw)
	if err != nil {
		return err
	}
	if count, err := r.RowsAffected(); err != nil || count != 1 {
		return ErrSubscribed
	}
	return nil
}

func (d *DB) FirstNode() (n FirstNode, err error) {
	raw, err := d.AdminState("first", "pending")
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &n)
	}
	return
}

func finishFirst(tx *sql.Tx, link Link) error {
	var raw []byte
	err := tx.QueryRow("SELECT data FROM admin_state WHERE scope='first' AND name='pending'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var n FirstNode
	if json.Unmarshal(raw, &n) != nil || n.Token != link.Key || n.Key != link.NetworkKey || len(link.Endpoints) != 1 || link.Endpoints[0] != (Endpoint{Address: n.Domain, Port: n.Port}) {
		return fault.New(fault.SSHPending, "finish or discard the first installation before importing another subscription")
	}
	if _, err = tx.Exec("UPDATE admin_state SET scope=? WHERE scope=? AND name IN (?,?)", n.Scope, n.From, "ssh.host/"+n.Address, "ssh.secret/"+n.Address); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM admin_state WHERE scope='first' AND name='pending'")
	return err
}

func (d *DB) ImportLink(link Link, replace bool) (*qdcrypt.Key, error) {
	var key *qdcrypt.Key
	if link.NetworkKey != "" {
		raw, err := hex.DecodeString(link.NetworkKey)
		if err != nil || len(raw) != qdcrypt.KeySize {
			return nil, fault.New(fault.InvalidLink, "the link carries a malformed network key")
		}
		key = (*qdcrypt.Key)(raw)
	}
	if link.Key == "" || len(link.Endpoints) == 0 {
		return nil, errNotALink
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if !replace {
		var imported bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM subscription WHERE id=1 AND key<>'')").Scan(&imported); err != nil {
			return nil, err
		}
		if imported {
			return nil, ErrSubscribed
		}
	}
	if err = finishFirst(tx, link); err != nil {
		return nil, err
	}
	sub := Subscription{URI: link.String(), Key: link.Key, Label: link.Label, Tag: link.Label, CreatedAt: time.Now().UnixMilli()}
	if _, err = tx.Exec(saveSubscription, sub.values()...); err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(link.Endpoints))
	for i, e := range link.Endpoints {
		nodes = append(nodes, Node{ID: i + 1, Name: e.String(), Role: "ingress", Address: e.Address, Port: e.Port, LatencyMs: -1})
	}
	if err = replaceNodes(tx, nodes); err != nil {
		return nil, err
	}
	if key != nil {
		if _, err = tx.Exec("INSERT INTO settings (key, value) VALUES ('networkKey', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", link.NetworkKey); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return key, nil
}

func ParseLink(raw string) (Link, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Link{}, errNotALink
	}

	u, err := url.Parse(raw)
	if err != nil || u.Scheme != linkScheme {
		return Link{}, errNotALink
	}
	if u.User == nil || u.User.Username() == "" {
		return Link{}, errors.New("the link carries no key")
	}

	primary, err := parseEndpoint(u.Host)
	if err != nil {
		return Link{}, err
	}

	link := Link{
		Key:        u.User.Username(),
		Label:      u.Fragment,
		NetworkKey: u.Query().Get("k"),
		Endpoints:  []Endpoint{primary},
	}

	for _, alt := range u.Query()["alt"] {
		e, err := parseEndpoint(alt)
		if err != nil {
			continue
		}
		link.Endpoints = append(link.Endpoints, e)
	}
	return link, nil
}

func (e Endpoint) String() string { return net.JoinHostPort(e.Address, strconv.Itoa(e.Port)) }

func parseEndpoint(hostPort string) (Endpoint, error) {
	if hostPort == "" || strings.ContainsAny(hostPort, " \t\r\n") {
		return Endpoint{}, errors.New("the link names no node")
	}

	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		if ip, e := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(hostPort, "["), "]")); e == nil {
			return Endpoint{Address: ip.String(), Port: 443}, nil
		}
		if strings.ContainsAny(hostPort, ":[]") {
			return Endpoint{}, errors.New("invalid node address")
		}
		return Endpoint{Address: hostPort, Port: 443}, nil
	}
	if host == "" {
		return Endpoint{}, errors.New("the link names no node")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return Endpoint{}, fmt.Errorf("%q is not a port", port)
	}
	return Endpoint{Address: host, Port: n}, nil
}

func (l Link) String() string {
	u := url.URL{
		Scheme:   linkScheme,
		User:     url.User(l.Key),
		Fragment: l.Label,
	}
	var parts []string
	if l.NetworkKey != "" {
		parts = append(parts, "k="+queryText(l.NetworkKey))
	}

	for i, e := range l.Endpoints {
		if i == 0 {
			u.Host = e.String()
		} else {
			parts = append(parts, "alt="+queryText(e.String()))
		}
	}

	u.RawQuery = strings.Join(parts, "&")
	return u.String()
}

var keepInQuery = strings.NewReplacer("%2F", "/", "%3A", ":", "%2C", ",", "%40", "@")

func queryText(s string) string { return keepInQuery.Replace(url.QueryEscape(s)) }
