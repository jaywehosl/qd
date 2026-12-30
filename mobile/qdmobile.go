package qdmobile

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jaywehosl/qd/internal/clientapi"
	"github.com/jaywehosl/qd/internal/clientdns"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/domainroute"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/panel"
	"github.com/jaywehosl/qd/internal/qcli"
	"github.com/jaywehosl/qd/internal/qcli/packet"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv/uplink/quicconn"
	"github.com/jaywehosl/qd/internal/quiet"
	"github.com/jaywehosl/qd/internal/qwire"
	"github.com/jaywehosl/qd/internal/relay"
	"github.com/jaywehosl/qd/internal/update"
)

const (
	localIP      = "10.7.0.2"
	localPrefix  = 24
	dnsIP        = "10.7.0.53"
	safeMTU      = 1392
	localMTU     = 65535
	localSegment = 15860
	coreThreads  = 4

	readers = 1
)

type Protector interface {
	Protect(fd int) bool
	Lookup(host string) string
}

type Host interface {
	Seal(binding string, data []byte) ([]byte, error)
	Unseal(binding string, data []byte) ([]byte, error)
	Establish(plan string) int
	Teardown()
	Note(text string)
	Owner(proto int, source string, sourcePort int, target string, targetPort int) string
	Install(path string) bool
	Raise() bool
	Lower()
	Apps() string
	Changed()
}

type Client struct {
	mu sync.Mutex

	db      *clientstate.DB
	adblock *clientapi.Adblock
	api     *clientapi.API
	host    Host
	device  clientapi.Device

	protector Protector
	talk      *qwire.Dialer
	marks     *marks
	names     *domainroute.Table
	relays    *relay.Pool
	key       *qdcrypt.Key
	session   uint32
	mtu       int
	rate      atomic.Int64
	profile   atomic.Pointer[string]
	netTag    string
	pathTag   string
	pathCheck *pathCheck
	migrateMu sync.Mutex
	quit      chan struct{}

	running  bool
	carried  string
	wanted   atomic.Bool
	stop     chan struct{}
	live     *qcli.Tunnel
	liveStop context.CancelFunc
	dialing  context.CancelFunc
	src      packet.Source
	turn     sync.Mutex
	server   string
	appSplit string
	dns      *clientdns.Resolver
	gone     chan struct{}
	dir      string

	page    string
	waiting []chan error
	apps    []clientapi.Process
	appsAt  time.Time
	listing bool
	listed  sync.Once
	seat    *panel.Seat
}

func SetZone(name string) {
	if zone, err := time.LoadLocation(name); err == nil {
		time.Local = zone
	}
}

func Open(stateDir string, host Host, protector Protector, deviceID, model, name string) (*Client, error) {
	update.Kind = "android"
	runtime.GOMAXPROCS(min(runtime.NumCPU(), coreThreads))
	markJournal(stateDir)
	log.SetOutput(quiet.Writer(log.Writer()))
	say("open: state=%s version=%s", stateDir, update.Version)

	db, err := clientstate.Open(filepath.Join(stateDir, "client.db"))
	if err != nil {
		return nil, err
	}
	quicconn.Tokens = db.Tokens()
	quicconn.ECH = db.ECH
	quicconn.OnlyV4.Store(true)

	settings, err := db.Settings()
	if err != nil {
		db.Close()
		return nil, err
	}

	c := &Client{
		db:        db,
		dir:       stateDir,
		host:      host,
		protector: protector,
		mtu:       safeMTU,
		quit:      make(chan struct{}),
		device: clientapi.Device{
			ID: deviceID, Platform: "android", Model: model, Kind: "phone", Name: name,
		},
	}
	c.rate.Store(int64(settings.FixedRate))
	c.profile.Store(&settings.BBRProfile)
	c.adblock = clientapi.NewAdblock(settings.Adblock)
	c.marks = newMarks(host)
	c.marks.reload(db)
	c.names = domainroute.New()
	c.loadNames()
	c.relays = &relay.Pool{
		Keep:   c.keeper(),
		Riding: c.ridingRelay,
		Lookup: func(host string) []netip.Addr { return lookupOn(c.protector, host) },
	}
	c.loadRelays()
	go c.relays.Follow(c.entrypoints)

	if raw, err := hex.DecodeString(settings.NetworkKey); err == nil && len(raw) == qdcrypt.KeySize {
		var k qdcrypt.Key
		copy(k[:], raw)
		c.key = &k
	}

	c.api = clientapi.New(db, platform{c: c}, c.adblock, c.key)
	c.upkeep()
	return c, nil
}

func lookupOn(protector Protector, host string) []netip.Addr {
	var out []netip.Addr
	for _, text := range strings.Split(protector.Lookup(host), ",") {
		if addr, err := netip.ParseAddr(text); err == nil {
			out = append(out, addr.Unmap())
		}
	}
	return out
}

func (c *Client) Close() error {
	close(c.quit)
	c.Disconnect()
	return c.db.Close()
}

func (c *Client) Import(uri string) error {
	if err := c.api.Import(uri); err != nil {
		say("import: %v", err)
		return err
	}
	say("import: link taken")
	return nil
}

func (c *Client) Imported() bool {
	sub, err := c.db.Subscription()
	return err == nil && sub.Imported
}

func (c *Client) Connect() error {
	err := c.api.Connect()
	c.settle(err)
	if err != nil && !errors.Is(err, clientapi.ErrStopped) {
		return errors.New(string(fault.Connection(err)))
	}
	return err
}

func (c *Client) Disconnect() error { return c.api.Disconnect() }

func (c *Client) StateJSON() string {
	blob, err := c.api.StateJSON()
	if err != nil {
		return "{}"
	}
	return blob
}

func (c *Client) SettingsJSON() string {
	blob, err := c.api.SettingsJSON()
	if err != nil {
		return "{}"
	}
	return blob
}

func (c *Client) MarkNoticeRead(id int) error { return c.api.MarkNoticeRead(id) }

func (c *Client) AboutJSON() string {
	blob, err := c.api.AboutJSON()
	if err != nil {
		return "{}"
	}
	return blob
}

func (c *Client) NodesJSON() string {
	blob, err := c.api.NodesJSON()
	if err != nil {
		return "[]"
	}
	return blob
}

func (c *Client) RulesJSON() string {
	blob, err := c.api.RulesJSON()
	if err != nil {
		return "{}"
	}
	return blob
}

func (c *Client) SaveRulesJSON(raw string) error { return c.api.SaveRulesJSON(raw) }

func (c *Client) ExportRules() (string, error) { return c.api.ExportRules() }

func (c *Client) ImportRules(code string) (int, error) { return c.api.ImportRules(code) }
func (c *Client) SaveSettingsJSON(raw string) error    { return c.api.SaveSettingsJSON(raw) }
func (c *Client) Reset(subscription bool) error {
	err := c.api.Reset(subscription)
	if err == nil && subscription {
		forgetJournal()
	}
	return err
}
func (c *Client) SetEgress(on bool) error  { return c.api.SetEgress(on) }
func (c *Client) SetAdblock(on bool) error { return c.api.SetAdblock(on) }

func (c *Client) Refresh() error {
	_, err := c.api.Refresh()
	return err
}

func (c *Client) Label() string {
	sub, err := c.db.Subscription()
	if err != nil {
		return ""
	}
	if sub.Label != "" {
		return sub.Label
	}
	return sub.Tag
}

func (c *Client) Node() string {
	node, ok := c.api.Selected()
	if !ok {
		return ""
	}
	return node.Name
}

func (c *Client) Ping() int {
	c.mu.Lock()
	warm := c.dns
	c.mu.Unlock()

	if warm != nil {
		if ms := warm.RTT(); ms >= 0 {
			return ms
		}
	}

	return -1
}

func (c *Client) loadRelays() {
	list, _ := c.db.Relays()
	settings, _ := c.db.Settings()
	c.relays.Set(list, settings.RelayMode)
}

func (c *Client) ridingRelay() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live == nil {
		return 0
	}
	return c.live.RelayID()
}

func (c *Client) entrypoints() []string {
	nodes, _ := c.db.Nodes()
	return clientapi.Entrypoints(nodes)
}
