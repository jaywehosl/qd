//go:build linux

package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	quic "github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/qsrv/uplink/quicconn"
	"github.com/jaywehosl/qd/internal/store"
	"github.com/jaywehosl/qd/internal/update"
)

var version = "dev"

func main() {
	iface := flag.String("iface", "", "interface, empty = autodetect by default route")
	dbPath := flag.String("db", "node.db", "where this node keeps the network database")

	confFlag := flag.String("config", configPath, "where this node keeps its identity")

	showVersion := flag.Bool("version", false, "print the version and exit")
	doInit := flag.Bool("init", false, "write a first-node database and exit")
	migrateOut := flag.String("migrate-out", "", "export a live node to a new SQLite file")
	migrateIn := flag.String("migrate-in", "", "preview a node move from a SQLite file")
	confirmMove := flag.String("confirm-migration", "", "apply the preview on an empty destination")

	wantHelp := flag.Bool("help", false, "what this node can be asked to do")
	helpInit := flag.Bool("help-init", false, "arguments of -init")
	wantStatus := flag.Bool("status", false, "what this node is and what it sees")
	wantRestart := flag.Bool("restart", false, "restart the service")
	listAdmins := flag.Bool("admins", false, "list the administrators of this network")
	addAdmin := flag.String("admin-add", "", "add an administrator and print its link")
	addAdminGroup := flag.String("admin-group", "", "-admin-add: group for the new administrator, empty = the first one")
	certHook := flag.Bool("cert-hook", false, "rewrite the certbot renewal hook")
	checkRetired := flag.Bool("check-retired", false, "verify a retirement receipt on this installation")
	var opts initOptions
	flag.BoolVar(&opts.joinStdin, "join-stdin", false, "-init: read the joining credentials and temporary identity from stdin")
	flag.BoolVar(&opts.firstStdin, "first-stdin", false, "-init: read first node credentials from stdin")
	flag.StringVar(&opts.networkKey, "key", "", "-init: network key to join, empty = mint one and start a network")
	flag.IntVar(&opts.port, "port", store.DefaultPort, "-init: udp port this node answers on")
	flag.StringVar(&opts.address, "address", "", "-init: address clients dial, empty = autodetect")
	flag.StringVar(&opts.role, "role", string(netstate.RoleIngress), "-init: ingress or egress")
	flag.IntVar(&opts.nodeID, "node-id", 0, "-init: number the panel gave this node, 0 = let the database choose")
	flag.IntVar(&opts.natSlot, "nat-slot", -1, "-init: slot of 198.18.0.0/15 this node hands IPv6-only sites from, -1 = the first free")
	flag.StringVar(&opts.nodeTag, "tag", "", "-init: name of this node, empty = pick from the pool")
	flag.StringVar(&opts.nodeUUID, "node-uuid", "", "-init: uuid of this node, empty = mint one")
	flag.StringVar(&opts.adminTag, "admin", "", "-init: tag of the administrator")
	flag.StringVar(&opts.adminUUID, "admin-uuid", "", "-init: uuid of the administrator, empty = mint one")
	flag.StringVar(&opts.groupTag, "group", "", "-init: tag of the first group, empty = create none")
	flag.StringVar(&opts.authority, "authority", "", "-init: host:port this node answers as")
	flag.StringVar(&opts.certPath, "cert", "", "-init: certificate for this node")
	flag.StringVar(&opts.keyPath, "key-file", "", "-init: private key for this node")
	flag.StringVar(&opts.dnsPrimary, "dns1", "1.1.1.1", "-init: first upstream resolver")
	flag.StringVar(&opts.dnsSecondary, "dns2", "8.8.8.8", "-init: second upstream resolver")
	flag.IntVar(&opts.dnsCache, "dns-cache", 4096, "-init: names held in the resolver cache")
	flag.IntVar(&opts.dnsMinTTL, "dns-min-ttl", 60, "-init: lower ttl bound, seconds")
	flag.IntVar(&opts.dnsMaxTTL, "dns-max-ttl", 3600, "-init: upper ttl bound, seconds")
	flag.IntVar(&opts.dnsStale, "dns-stale", 60, "-init: serve-stale window, seconds")
	flag.Parse()
	if *checkRetired {
		if !verifyRetirement() {
			fatal("retirement receipt does not match this installation")
		}
		return
	}

	if migrationRequested() {
		if err := migrateNode(*dbPath, *confFlag, *migrateOut, *migrateIn, *confirmMove, opts); err != nil {
			fatal("migration: %v", err)
		}
		return
	}
	if *showVersion {
		fmt.Println(version)
		return
	}
	if *doInit {
		opts.configAt = *confFlag
		if err := runInit(*dbPath, *iface, opts); err != nil {
			fatal("init: %v", err)
		}
		return
	}
	if *wantHelp {
		showHelp()
		return
	}
	if *helpInit {
		showInitHelp()
		return
	}
	if *wantRestart {
		if err := runRestart(); err != nil {
			fatal("restart: %v", err)
		}
		return
	}

	conf, err := readConfig(*confFlag)
	if err != nil {
		fatal("config %s: %v", *confFlag, err)
	}

	if *wantStatus {
		if err := runStatus(conf, *dbPath); err != nil {
			fatal("status: %v", err)
		}
		return
	}
	if *listAdmins {
		if err := runAdmins(conf, *dbPath); err != nil {
			fatal("admins: %v", err)
		}
		return
	}
	if *addAdmin != "" {
		if err := runAdminAdd(conf, *dbPath, *addAdmin, *addAdminGroup); err != nil {
			fatal("admin-add: %v", err)
		}
		return
	}
	if *certHook {
		if err := runCertHook(conf); err != nil {
			fatal("cert-hook: %v", err)
		}
		return
	}
	if conf.DB != "" && *dbPath == "node.db" {
		*dbPath = conf.DB
	}
	want := conf.identity()
	if want.UUID == "" {
		want.UUID = readSelfUUID(*dbPath)
	}

	logs := captureOutput(4000)

	dev, err := defaultDevice(*iface)
	if err != nil {
		fatal("%v", err)
	}

	link, err := net.InterfaceByName(dev)
	if err != nil {
		fatal("interface %s: %v", dev, err)
	}

	serverIP, err := primaryIPv4(link)
	if err != nil {
		fatal("%v", err)
	}

	db, err := store.Open(*dbPath)
	if err != nil {
		fatal("database: %v", err)
	}
	defer db.Close()
	if pending, err := db.Pending(); err != nil {
		fatal("restore journal: %v", err)
	} else if pending != nil {
		if _, err := db.Resolve(pending.ID, "", false); err != nil {
			fatal("restore recovery: %v", err)
		}
		fmt.Println("database   reverted an unconfirmed restore after restart")
	}

	now := time.Now().UnixMilli()

	key, err := db.NetworkKey(now)
	if err != nil {
		fatal("network key: %v", err)
	}

	self, err := db.SelfNode(want, serverIP.String(), now)
	if err != nil {
		fatal("database: %v", err)
	}

	if err := db.SelfEntrypoint(self, now); err != nil {
		fatal("database: %v", err)
	}

	settings, err := db.NetworkSettings()
	if err != nil {
		fatal("settings: %v", err)
	}

	var netKey qdcrypt.Key
	raw, err := hex.DecodeString(key)
	if err != nil || len(raw) != qdcrypt.KeySize {
		fatal("network key must be %d hex chars", qdcrypt.KeySize*2)
	}
	copy(netKey[:], raw)

	authority := self.TLSAuthority()

	certPath, keyPath := self.CertPath, self.KeyPath
	if missing := missingFile(certPath, keyPath); missing != "" {
		fmt.Printf("tls        %s is not here, standing up on a self-signed certificate\n", missing)
		certPath, keyPath = "", ""
	}

	tlsConf, err := loadTLS(certPath, keyPath, authority, conf.Chain == "short")
	if err != nil {
		fatal("tls: %v", err)
	}
	if err := holdTickets(tlsConf, filepath.Dir(*dbPath)); err != nil {
		fmt.Printf("tickets    kept in memory only, they die with the process: %v\n", err)
	}

	fmt.Printf("version    %s\n", version)
	fmt.Printf("interface  %s\n", dev)
	fmt.Printf("server ip  %s\n", serverIP)
	fmt.Printf("database   %s, this node is #%d (%s, %s)\n", *dbPath, self.ID, self.Tag, self.Role)
	if !self.Enable {
		fmt.Printf("carrying   off, it answers the panel and takes no client traffic\n")
	}
	if certPath == "" {
		fmt.Printf("tls        self-signed: clients refuse this node until it has a certificate they trust\n")
	} else {
		fmt.Printf("tls        %s, %d certificates served\n", certPath, len(tlsConf.Certificates[0].Certificate))
	}
	var state *controlState
	held := func() *store.DB {
		if state != nil {
			return state.data()
		}
		return db
	}

	ech := newECH(held, key, settings, func(name string) { keepECH(*confFlag, name) })
	ech.serve(tlsConf)
	quicconn.ECH = ech.publicList
	keepPort(*confFlag, self.Port)
	keepNAT(*confFlag, self.NATSlot)
	qsrv.AllowV6(settings.IPv6)
	quicconn.OnlyV4.Store(!settings.IPv6)
	switch {
	case qsrv.HoldsV6():
		fmt.Printf("nat46      slot %d, IPv6-only sites get addresses from %s\n", self.NATSlot, qsrv.NATSlot(self.NATSlot))
	case settings.IPv6:
		fmt.Printf("ipv6       on in the network settings, but this server has no global v6 address\n")
	default:
		fmt.Printf("ipv6       off in the network settings: clients get no v6, no AAAA and no NAT46, peers are dialed over v4\n")
	}

	admission := newGate()
	admission.setNetwork(key)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shelf := &update.Shelf{
		Dir:    filepath.Join(filepath.Dir(*dbPath), "updates"),
		Client: &http.Client{Timeout: 10 * time.Minute},
		Target: func() string { return mustSettings(held()).ClientVersion },
		Log:    func(format string, args ...any) { log.Printf(format, args...) },
	}

	node := qsrv.New(qsrv.Config{
		Listen:    fmt.Sprintf(":%d", self.Port),
		Authority: authority,
		SelfID:    self.UUID,
		SelfTag:   self.Tag,
		NATSlot:   self.NATSlot,
		Pool:      poolOf(settings.Pool),
		TLS:       tlsConf,
		Token:     key,
		Verify:    admission.verify,
		Admit:     admission.admit,
		Seat: func(g qsrv.Grant, device string) bool {
			return state.seatFree(g, device)
		},
		Reset: resetKey(filepath.Dir(*dbPath)),
		Shelf: shelf,
		Peers: peersFrom(held, self.ID),
		Tune:  func() qsrv.Tunables { return tunablesFrom(mustSettings(held())) },
		Ask: func(op string, body []byte, auth string) (any, error) {
			return askNode(state, op, body, auth)
		},
		Log: func(format string, args ...any) { log.Printf(format, args...) },
	})

	watch := watchPresence(func() map[uint32]seen { return sampleSessions(node) })

	state = &controlState{
		bootstrapUID: conf.BootstrapUID,
		tag:          self.Tag, role: string(self.Role), address: self.Address, uuid: self.UUID,
		enable: self.Enable, key: key, id: self.ID, port: self.Port,
		dbPath: *dbPath, started: time.Now(), shelf: shelf,
		netKey:   &netKey,
		metrics:  startMetrics(dev, watch.Live),
		logs:     logs,
		watch:    watch,
		epoch:    time.Now().Unix(),
		node:     node,
		gate:     admission,
		ech:      ech,
		confPath: *confFlag,
		restart: func() {
			binary, err := os.Executable()
			if err != nil {
				binary = os.Args[0]
			}
			os.Unsetenv("QD_BRUTAL_MBPS")
			os.Unsetenv("QD_BBR_PROFILE")
			fatal("restart: %v", syscall.Exec(binary, os.Args, os.Environ()))
		},
	}

	state.base.Store(db)

	if mine := state.mySession(); mine != 0 {
		fmt.Printf("identity   session %d, the number peer nodes know this one by\n", mine)
	} else {
		fmt.Printf("identity   none yet, the panel has not given this node a secret\n")
	}
	state.applySelf()
	state.syncSessions()
	go state.keepSessions()
	state.startResolver()
	servePprof()
	go state.recordTelemetry()

	fmt.Printf("quic       udp/%d, authority %s, pool %s\n", self.Port, authority, settings.Pool)
	os.Unsetenv("QD_BRUTAL_MBPS")
	os.Setenv("QD_BBR_PROFILE", settings.BBRProfile)
	if settings.BrutalMbit > 0 {
		os.Setenv("QD_BRUTAL_MBPS", fmt.Sprint(settings.BrutalMbit))
		fmt.Printf("congestion brutal, %d Mbit/s regardless of loss\n", settings.BrutalMbit)
	} else if os.Getenv("QD_CC") == "cubic" {
		fmt.Printf("congestion cubic\n")
	} else {
		fmt.Printf("congestion bbr, %s profile\n", settings.BBRProfile)
	}
	fmt.Println()

	if settings.StatsSeconds > 0 {
		go func() {
			t := time.NewTicker(time.Duration(settings.StatsSeconds) * time.Second)
			defer t.Stop()
			for range t.C {
				printStats(node)
			}
		}()
	}

	go node.Remember(ctx, *dbPath+".nat46")
	go runNode(ctx, node)

	<-ctx.Done()
	fmt.Println("\nstopping")
	printStats(node)
}

func mustSettings(db *store.DB) store.NetworkSettings {
	s, _ := db.NetworkSettings()
	return s
}

func printStats(node *qsrv.Node) {
	sessions, transits, refused := node.Live()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	bbr, brutal := quic.CongestionSenders()
	outlets, links := qsrv.Dropped()
	_, missed := quic.DatagramStats()
	overrun, backlog := quic.ReceiveBacklog()
	lost, sent := quic.LossStats()
	fmt.Printf("sessions=%d transits=%d refused=%d goroutines=%d heap=%dMB sys=%dMB senders bbr=%d brutal=%d dropped outlet=%d link=%d shed=%d missed=%d unread=%d overrun=%d backlog=%d late=%dms lost=%d sent=%d\n",
		sessions, transits, refused, runtime.NumGoroutine(), mem.HeapAlloc>>20, mem.Sys>>20, bbr, brutal, outlets, links, quic.DatagramsShed(), missed, http3.StreamDatagramsDropped(), overrun, backlog, quic.ReceiveLate().Milliseconds(), lost, sent)

	for _, s := range node.Sessions() {
		if s.PktUp == 0 && s.PktDown == 0 {
			continue
		}
		held := fmt.Sprint(s.Addresses)
		if s.Transit {
			held = "transit"
		}
		fmt.Printf("  session %d seat %d  %s  %s  out %d pkt / %s  in %d pkt / %s\n",
			s.Session, s.Seat, held, s.Carriage, s.PktUp, human(s.Up), s.PktDown, human(s.Down))
	}
}

func human(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func defaultDevice(want string) (string, error) {
	if want != "" {
		return want, nil
	}
	out, err := exec.Command("ip", "route", "get", "8.8.8.8").Output()
	if err != nil {
		return "", fmt.Errorf("ip route get: %w", err)
	}
	fields := strings.Fields(string(out))
	for i, f := range fields {
		if f == "dev" && i+1 < len(fields) {
			return fields[i+1], nil
		}
	}
	return "", fmt.Errorf("cannot determine outbound interface")
}

func primaryIPv4(link *net.Interface) (netip.Addr, error) {
	addrs, err := link.Addrs()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		v4 := ipnet.IP.To4()
		if v4 == nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(v4)
		if ok && !addr.IsLoopback() {
			return addr, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("no ipv4 address on %s", link.Name)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(failing, "error: "+format+"\n", args...)
	os.Exit(1)
}

func sampleSessions(node *qsrv.Node) map[uint32]seen {
	out := map[uint32]seen{}
	for _, s := range node.Sessions() {
		where := s.Peer
		if where == "" {
			where = s.Address.Addr().String()
		}

		total := out[s.Session]
		if total.Seats == nil {
			total.Seats = map[uint32]string{}
		}
		total.Seats[s.Seat] = where
		total.Transit = s.Transit
		total.Up += s.Up
		total.Down += s.Down
		total.PktUp += s.PktUp
		total.PktDown += s.PktDown
		if last := s.LastSeen * 1000; last >= total.LastSeen {
			total.LastSeen = last
			total.Client = where
		}
		out[s.Session] = total
	}
	return out
}

func missingFile(paths ...string) string {
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			return path
		}
	}
	return ""
}
