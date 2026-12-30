//go:build linux

package main

import (
	"strings"
	"time"

	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
	"github.com/jaywehosl/qd/internal/qsrv"
	"github.com/jaywehosl/qd/internal/store"
	"github.com/jaywehosl/qd/internal/update"
)

type deviceClaim struct {
	Fingerprint string `json:"device"`
	Platform    string `json:"platform"`
	Model       string `json:"model"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Build       string `json:"build"`
}

func (claim deviceClaim) device() store.Device {
	return store.Device{
		Fingerprint: claim.Fingerprint,
		Platform:    claim.Platform,
		Model:       claim.Model,
		Kind:        claim.Kind,
		Name:        claim.Name,
		Version:     claim.built(),
	}
}

type owner struct {
	client int
	limit  int
}

func (state *controlState) seatFree(grant qsrv.Grant, device string) bool {
	who, known := state.gate.ownerOf(grant.Session)
	if !known {
		return true
	}
	if device == "" {
		return who.limit <= 0
	}
	db := state.data()
	held, seen, err := db.Device(who.client, device)
	if err != nil {
		return true
	}
	if seen {
		return !held.Blocked
	}
	if who.limit > 0 {
		if count, err := db.CountDevices(who.client); err == nil && count >= who.limit {
			return false
		}
	}
	db.RecordDevice(who.client, state.id, store.Device{Fingerprint: device}, time.Now().UnixMilli())
	return true
}

func (state *controlState) admit(client netstate.Client, group *netstate.Group, claim deviceClaim) error {
	if claim.Fingerprint == "" {
		return nil
	}

	known, seen, err := state.data().Device(client.ID, claim.Fingerprint)
	if err != nil {
		return nil
	}
	if seen && known.Blocked {
		return fault.New(fault.Blocked, "this device has been blocked by the administrator")
	}

	if !seen {
		if limit := deviceLimit(client, group); limit > 0 {
			count, err := state.data().CountDevices(client.ID)
			if err == nil && count >= limit {
				return fault.New(fault.DeviceLimit, "this subscription already uses its allowance of devices")
			}
		}
	}

	state.data().RecordDevice(client.ID, state.id, claim.device(), time.Now().UnixMilli())
	return nil
}

func deviceLimit(client netstate.Client, group *netstate.Group) int {
	if client.DeviceLimit > 0 || group == nil {
		return client.DeviceLimit
	}
	return group.DeviceLimit
}

func (state *controlState) seeAgain(client netstate.Client, claim deviceClaim) {
	if claim.Fingerprint == "" {
		return
	}
	if _, seen, err := state.data().Device(client.ID, claim.Fingerprint); err != nil || !seen {
		return
	}
	state.data().RecordDevice(client.ID, state.id, claim.device(), time.Now().UnixMilli())
}

func (claim deviceClaim) built() string {
	if claim.Build == "core" && claim.Version != "" {
		return claim.Version + " core"
	}
	return claim.Version
}

func judged(settings store.NetworkSettings, group *netstate.Group, claim deviceClaim) update.Verdict {
	dev, core := false, false
	if group != nil {
		dev, core = group.AllowDev, group.AllowCore
	}
	return update.Judge(claim.Version, claim.Build, settings.ClientVersion,
		strings.Split(settings.ClientReleases, "\n"), dev, core)
}
