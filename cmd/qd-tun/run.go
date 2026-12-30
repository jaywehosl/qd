//go:build windows || linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"encoding/hex"

	"github.com/jaywehosl/qd/internal/clientapi"
	"github.com/jaywehosl/qd/internal/clientstate"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/pace"
	"github.com/jaywehosl/qd/internal/qdcrypt"
	"github.com/jaywehosl/qd/internal/qsrv/uplink/quicconn"
	"github.com/jaywehosl/qd/internal/quiet"
	"github.com/jaywehosl/qd/internal/update"
)

var (
	updated  = make(chan struct{}, 1)
	stateDir string
	arrived  bool
)

func runClient(opts runOptions) error {
	if opts.StatePath == defaultStatePath() {
		moveLegacyState()
	}
	if !embedded {
		redirectOutput(opts.StatePath)
	}
	log.SetOutput(quiet.Writer(log.Writer()))
	standFull()

	first, release := true, func() {}
	if paneDev == "" {
		first, release = claimInstance()
	}
	if !first {
		if embedded {
			tellParent(map[string]any{"error": "another qd client is already running on this machine"})
			return fmt.Errorf("another qd client is already running")
		}
		if knock() {
			fmt.Printf("single   already running, brought its page up\n")
			return nil
		}
		if first, release = claimInstance(); !first {
			fmt.Printf("single   already running, but it did not answer\n")
			return nil
		}
	}
	defer release()

	db, err := clientstate.Open(opts.StatePath)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	defer db.Close()
	quicconn.Tokens = db.Tokens()
	quicconn.ECH = db.ECH
	quicconn.OnlyV4.Store(true)
	stateDir = filepath.Dir(opts.StatePath)
	settleUpdate(db)

	reloadProcessRules(db)
	setCarriage(settingsCarriage(db))
	settingsRelays(db)
	go relays.Follow(func() []string {
		nodes, _ := db.Nodes()
		return clientapi.Entrypoints(nodes)
	})

	settings, err := db.Settings()
	if err != nil {
		return err
	}
	adblock := clientapi.NewAdblock(settings.Adblock)

	keyText := opts.Key
	if keyText == "" {
		keyText = settings.NetworkKey
	}

	var key *qdcrypt.Key
	mtu := opts.MTU
	if keyText != "" {
		raw, err := hex.DecodeString(keyText)
		if err != nil || len(raw) != qdcrypt.KeySize {
			return fmt.Errorf("key must be %d hex chars", qdcrypt.KeySize*2)
		}
		var k qdcrypt.Key
		copy(k[:], raw)
		key = &k
		opts.key = key
		if settings.NetworkKey != keyText {
			settings.NetworkKey = keyText
			if err := db.SaveSettings(settings); err != nil {
				fmt.Printf("network  key not stored: %v\n", err)
			}
		}
		fmt.Printf("network  key known, mtu %d\n", mtu)
	} else {
		fmt.Printf("network  no key yet, a subscription link brings one\n")
	}

	var admin *adminUI
	var api *clientapi.API
	var tun *tunnel

	tun = newTunnel(tunnelConfig{
		MTU:     mtu,
		Workers: opts.Readers,
		Tickets: db.Tickets(),
		History: db,
		DNS:     opts.DNS,
		Adblock: adblock.On,
		Token: func() string {
			sub, err := db.Subscription()
			if err != nil {
				return ""
			}
			return sub.Key
		},
		Peers: func() []string {
			out := []string{}
			if nodes, err := db.Nodes(); err == nil {
				for _, n := range nodes {
					out = append(out, n.Address)
				}
			}
			if api != nil {
				out = append(out, api.Peers()...)
			}
			if admin != nil {
				out = append(out, admin.Peers()...)
			}
			out = append(out, relays.Hosts()...)
			return out
		},
		Lost: func() {
			for pause := comeBack(0); ; pause = comeBack(pause) {
				if !tun.swift.Swap(false) {
					time.Sleep(pause)
				}
				if !tun.Wanted() || tun.Running() {
					return
				}
				sub, err := db.Subscription()
				if err != nil || !sub.Imported || api == nil {
					return
				}
				err = api.Reconnect()
				if fault.Of(err) == fault.NoEntry {
					tun.wanted.Store(false)
					return
				}
				if err == nil {
					return
				}
				fmt.Printf("carry    could not come back, next try in %s: %v\n", comeBack(pause), err)
			}
		},
		Announce: func(op string) {
			sub, err := db.Subscription()
			if err != nil || !sub.Imported {
				return
			}
			nodes, err := db.Nodes()
			if err != nil {
				return
			}
			if api == nil {
				return
			}
			clientapi.Announce(op, nodes, sub.Key, deviceOf(), nodeTalk)
		},
		Key: key,
	})

	api = clientapi.New(db, hostPlatform{tun: tun, db: db}, adblock, opts.key)
	api.Fake(opts.FakeUpdate)

	if !embedded {
		admin = newAdminUI(key, db)
	}
	api.OnSubscriptionChanged = func() {
		if admin != nil {
			admin.SetKey(api.Key())
		}
	}
	go api.Greet()

	ui, err := startLocalUI(opts.UIHost, opts.UIPort, withSetup(admin.WithSetup(api.Routes(), api.Import), db, tun), admin, func() bool {
		sub, err := db.Subscription()
		return err == nil && sub.Admin
	})
	if err != nil {
		return fmt.Errorf("local page: %w", err)
	}

	if admin != nil {
		ui.SetFeed(admin.Feed)
	}

	pageURL := ui.URL()
	bindPane(opts.StatePath, pageURL, ui.Token())
	if paneDev != "" {
		if u, err := url.Parse(paneDev); err == nil {
			ui.Allow(u.Scheme + "://" + u.Host)
		}
		fmt.Printf("dev      %s/client?t=%s\n", strings.TrimSuffix(paneDev, "/"), ui.Token())
	}
	fmt.Printf("version  %s %s\n", update.Version, update.Kind)
	fmt.Printf("state    %s\n", opts.StatePath)
	fmt.Printf("page     %s\n", pageURL)

	sub, err := db.Subscription()
	if err != nil {
		return err
	}
	if sub.Imported {
		fmt.Printf("key      %s (%s)\n", shorten(sub.Key), sub.Label)
	} else {
		fmt.Printf("key      none yet — open the page and paste a qd:// link\n")
	}

	stop := make(chan struct{})
	go api.KeepFresh(stop)
	go api.KeepProbing(stop, 60*time.Second)
	if !embedded {
		startGuard(tun, stop)
	}

	quit := make(chan struct{})
	trayed, untray := true, func() {}
	if embedded {
		tellParent(map[string]any{"api": ui.Base(), "token": ui.Token()})
		go func() {
			io.Copy(io.Discard, os.Stdin)
			close(quit)
		}()
	} else {
		go answerKnocks(func() {
			held, _ := db.Settings()
			if held.ManualBehaviour == "connect" || held.ManualBehaviour == "openConnect" {
				go func() {
					if err := api.Connect(); err != nil {
						fmt.Printf("connect  %v\n", err)
					}
				}()
			}
			openPage(ui.Entry())
		}, stop)
		trayed, untray = startShell(db, tun, ui, api, quit, stop)
	}
	defer untray()

	tellUp()

	behaviour := settings.ManualBehaviour
	if opts.Autostart {
		behaviour = settings.AutostartBehaviour
	}
	if headless || embedded {
		behaviour = ""
	}

	resume, _ := db.Value(resumeKey)
	if resume != "" {
		db.SetValue(resumeKey, "")
	}
	if (opts.Connect || resume != "" || behaviour == "connect" || behaviour == "openConnect") && sub.Imported {
		if err := api.Connect(); err != nil && !errors.Is(err, clientapi.ErrStopped) && fault.Of(err) != fault.NoEntry {
			fmt.Printf("connect  %v, trying again until the network lets it\n", err)
			tun.wanted.Store(true)
			go tun.cfg.Lost()
		}
	}
	if !embedded && (!trayed || arrived || behaviour == "open" || behaviour == "openConnect") {
		openPage(ui.Entry())
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	var deadline <-chan time.Time
	if opts.Duration > 0 {
		t := time.NewTimer(opts.Duration)
		defer t.Stop()
		deadline = t.C
	}

	handing := false
	select {
	case <-sig:
	case <-quit:
	case <-updated:
		handing = true
	case <-deadline:
	}
	if !handing {
		shutWindow()
	}

	go func() {
		time.Sleep(exitWait)
		fmt.Printf("exit     the shutdown did not finish in %s, leaving anyway\n", exitWait)
		flushLog()
		os.Exit(0)
	}()
	close(stop)
	tun.Stop()
	releaseDriver()
	return nil
}

const exitWait = 8 * time.Second

const resumeKey = "resumeTunnel"

func shorten(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:12] + "…"
}

func tellParent(what map[string]any) {
	line, err := json.Marshal(map[string]any{"qdEmbedded": what})
	if err != nil {
		return
	}
	fmt.Printf("%s\n", line)
}

func comeBack(was time.Duration) time.Duration { return pace.Backoff(was) }
