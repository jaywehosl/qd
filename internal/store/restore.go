package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/jaywehosl/qd/internal/fault"
)

type Operation struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	Finished   int64  `json:"finished,omitempty"`
	Deadline   int64  `json:"deadline"`
	ServerTime int64  `json:"serverTime,omitempty"`
	Device     string `json:"device,omitempty"`
	Restarting bool   `json:"restarting,omitempty"`
	Stamp
}

const (
	Pending    = "pending"
	Confirmed  = "confirmed"
	Reverted   = "rolled_back"
	NotApplied = "not_applied"
)

func (s *Snapshot) write(tx *sql.Tx, version int) error {
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`DELETE FROM clients; DELETE FROM groups; DELETE FROM nodes; DELETE FROM dns_records; DELETE FROM sqlite_sequence WHERE name='dns_records'; DELETE FROM network`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO network(id,key,created_at) VALUES(1,?,?)`, s.Key, now); err != nil {
		return err
	}
	target := &DB{tx: tx}
	if err := target.SaveNetworkSettings(s.Settings); err != nil {
		return err
	}
	for _, n := range s.Nodes {
		if _, err := tx.Exec(`INSERT INTO nodes(id,uid,tag,address,port,role,enable,uuid,dns_primary,dns_secondary,authority,cert_path,key_path,nat_slot,created_at)
  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, n.ID, n.UID, n.Tag, n.Address, n.Port, n.Role, n.Enable, n.UUID, n.DNSPrimary, n.DNSSecondary, n.Authority, n.CertPath, n.KeyPath, n.NATSlot, now); err != nil {
			return err
		}
	}
	for _, e := range s.Entrypoints {
		if _, err := tx.Exec(`INSERT INTO entrypoints(id,uid,node_id,port,remark,enable,created_at) VALUES(?,?,?,?,?,?,?)`, e.ID, e.UID, e.NodeID, e.Port, e.Remark, e.Enable, now); err != nil {
			return err
		}
	}
	for _, g := range s.Groups {
		if _, err := tx.Exec(`INSERT INTO groups(id,uid,tag,allow_exit,allow_dev,allow_core,device_limit,created_at) VALUES(?,?,?,?,?,?,?,?)`, g.ID, g.UID, g.Tag, g.AllowExit, g.AllowDev, g.AllowCore, g.DeviceLimit, now); err != nil {
			return err
		}
		for _, e := range g.EntrypointIDs {
			if _, err := tx.Exec(`INSERT INTO group_entrypoints(group_id,entrypoint_id) VALUES(?,?)`, g.ID, e); err != nil {
				return err
			}
		}
	}
	for _, c := range s.Clients {
		if _, err := tx.Exec(`INSERT INTO clients(id,uid,tag,uuid,group_id,enable,expiry_at,comment,admin,device_limit,allow_exit,created_at)
    VALUES(?,?,?,?,NULLIF(?,0),?,?,?,?,?,?,?)`, c.ID, c.UID, c.Tag, c.UUID, c.GroupID, c.Enable, c.ExpiryAt, c.Comment, c.Admin, c.DeviceLimit, c.AllowExit, c.CreatedAt); err != nil {
			return err
		}
	}
	for _, r := range s.Records {
		if _, err := tx.Exec(`INSERT INTO dns_records(id,uid,suffix,v4,v6,comment,enable,allow) VALUES(?,?,?,?,?,?,?,?)`, r.ID, r.UID, r.Suffix, r.V4, r.V6, r.Comment, r.Enable, r.Allow); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM devices WHERE blocked=1 AND first_seen=0 AND last_seen=0; UPDATE devices SET blocked=0 WHERE blocked<>0`); err != nil {
		return err
	}
	for _, b := range s.Blocked {
		if _, err := tx.Exec(`INSERT INTO devices(client_id,fingerprint,blocked) VALUES(?,?,1)
  ON CONFLICT(client_id,fingerprint) DO UPDATE SET blocked=1`, b.Client, b.Fingerprint); err != nil {
			return err
		}
	}
	if version > 0 {
		if _, err := tx.Exec(`INSERT INTO revisions(number,created_at) VALUES(?,?)`, version, now); err != nil {
			return err
		}
	}
	got, err := target.readSnapshot()
	if err != nil {
		return err
	}
	if got.Stamp().Digest != s.Stamp().Digest || got.Revision != version {
		return fault.New(fault.Diverged, "configuration verification failed")
	}
	return nil
}

func (d *DB) Pending() (*Operation, error) {
	var op Operation
	err := d.query().QueryRow(`SELECT id,state,revision,digest,deadline,device,restarting FROM operations WHERE state='pending'`).Scan(&op.ID, &op.State, &op.Revision, &op.Digest, &op.Deadline, &op.Device, &op.Restarting)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &op, err
}

func (d *DB) Operation(id string) (Operation, error) {
	var op Operation
	err := d.query().QueryRow(`SELECT id,state,revision,digest,deadline,device,restarting,reason,finished_at FROM operations WHERE id=?`, id).Scan(&op.ID, &op.State, &op.Revision, &op.Digest, &op.Deadline, &op.Device, &op.Restarting, &op.Reason, &op.Finished)
	return op, err
}

var localTables = []string{"client_traffic", "devices", "ip_log", "exit_log"}

func remapClients(tx *sql.Tx, before, after *Snapshot, reverse bool) error {
	ids := map[string]int{}
	for _, c := range after.Clients {
		ids[c.UID] = c.ID
	}
	if _, err := tx.Exec("CREATE TEMP TABLE moves(src INTEGER PRIMARY KEY,dst INTEGER UNIQUE)"); err != nil {
		return err
	}
	for _, c := range before.Clients {
		if dst := ids[c.UID]; dst != 0 {
			if _, err := tx.Exec("INSERT INTO moves VALUES(?,?)", c.ID, dst); err != nil {
				return err
			}
		}
	}
	for _, table := range localTables {
		if reverse {
			if _, err := tx.Exec("DELETE FROM " + table + " WHERE client_id>0 AND client_id NOT IN (SELECT src FROM moves)"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE " + table + " SET client_id=-(SELECT dst FROM moves WHERE src=client_id) WHERE client_id>0"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE " + table + " SET client_id=-client_id WHERE client_id<0"); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec("DELETE FROM " + table + " WHERE client_id NOT IN (SELECT id FROM clients)"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE " + table + " SET client_id=-client_id"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE " + table + " SET client_id=(SELECT dst FROM moves WHERE src=-client_id) WHERE -client_id IN (SELECT src FROM moves)"); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec("DROP TABLE moves")
	return err
}

func purgeParked(tx *sql.Tx) error {
	for _, table := range localTables {
		if _, err := tx.Exec("DELETE FROM " + table + " WHERE client_id<0"); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) Apply(s *Snapshot, base Stamp, op Operation, admin string) (Operation, error) {
	if _, err := uuid.Parse(op.ID); err != nil {
		return Operation{}, err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return Operation{}, err
	}
	defer tx.Rollback()
	target := &DB{tx: tx}
	current, err := target.readSnapshot()
	if err != nil {
		return Operation{}, err
	}
	if err = s.Check(current.Key, admin); err != nil {
		return Operation{}, err
	}
	actor := current.Admin(admin)
	if actor == "" {
		return Operation{}, fault.New(fault.Access, "administrator unavailable")
	}
	if p, err := target.Pending(); err != nil {
		return Operation{}, err
	} else if p != nil {
		return Operation{}, fault.New(fault.Awaiting, "another restore awaits confirmation")
	}
	if current.Stamp() != base || op.Revision <= base.Revision || op.Digest != s.Stamp().Digest {
		return Operation{}, fault.New(fault.Changed, "configuration changed, refresh before applying")
	}
	var previous []byte
	now := time.Now().UnixMilli()
	if op.State == Pending {
		if op.Deadline <= now {
			return Operation{}, fault.New(fault.Receipt, "restore expired")
		}
		previous, err = json.Marshal(current)
		if err != nil {
			return Operation{}, err
		}
	} else if op.State != Confirmed || op.Revision != s.Revision {
		return Operation{}, fault.New(fault.SyncSource, "invalid synchronization")
	}
	kind, finished := "sync", now
	if op.State == Pending {
		kind, finished = "restore", 0
	}
	if op.Device != "" {
		if v, err := uuid.Parse(op.Device); err != nil || v == uuid.Nil || v.String() != op.Device {
			return Operation{}, errors.New("invalid panel ID")
		}
	}
	op.Restarting = RestartFields(current.Settings, s.Settings) != ""
	op.Finished = finished
	details, err := json.Marshal(transferDetails{Before: base, Target: op.Stamp, Changes: current.briefChanges(s)})
	if err != nil {
		return Operation{}, err
	}
	if _, err = tx.Exec(`INSERT INTO operations(id,actor,actor_tag,device,state,revision,digest,deadline,previous,created_at,kind,finished_at,restarting,details)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, op.ID, actor, current.actorTag(actor), op.Device, op.State, op.Revision, op.Digest, op.Deadline, previous, now, kind, finished, op.Restarting, string(details)); err != nil {
		return Operation{}, err
	}
	if err = remapClients(tx, current, s, false); err != nil {
		return Operation{}, err
	}
	if err = s.write(tx, op.Revision); err != nil {
		return Operation{}, err
	}
	if op.State == Confirmed {
		if err = purgeParked(tx); err != nil {
			return Operation{}, err
		}
		if err = target.RecordChange(base, op.Stamp); err != nil {
			return Operation{}, err
		}
	}
	return op, tx.Commit()
}

func (d *DB) Resolve(id, admin string, confirm bool) (Operation, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return Operation{}, err
	}
	defer tx.Rollback()
	target := &DB{tx: tx}
	op, err := target.Operation(id)
	if err != nil || op.State != Pending {
		return op, err
	}
	var old []byte
	var actor string
	if err = tx.QueryRow("SELECT actor,previous FROM operations WHERE id=?", id).Scan(&actor, &old); err != nil {
		return Operation{}, err
	}
	var prior Snapshot
	if err = json.Unmarshal(old, &prior); err != nil {
		return Operation{}, err
	}
	if admin != "" && prior.Admin(admin) != actor {
		return Operation{}, fault.New(fault.Access, "only the initiating administrator can decide")
	}
	current, err := target.readSnapshot()
	if err != nil {
		return Operation{}, err
	}
	now := time.Now().UnixMilli()
	reason := ""
	if confirm && admin != "" && now < op.Deadline {
		if current.Stamp() != op.Stamp {
			return Operation{}, fault.Errorf(fault.Changed, "configuration changed since restore %s", id)
		}
		if err = purgeParked(tx); err != nil {
			return Operation{}, err
		}
		op.State = Confirmed
	} else {
		switch {
		case now >= op.Deadline:
			reason = "expired"
		case admin == "":
			reason = "interrupted"
		default:
			reason = "cancelled"
		}
		op.Restarting = false
		if err = remapClients(tx, current, &prior, true); err != nil {
			return Operation{}, err
		}
		op.State = Reverted
		op.Revision = max(op.Revision, current.Revision) + 1
		op.Digest = prior.Stamp().Digest
		if err = prior.write(tx, op.Revision); err != nil {
			return Operation{}, err
		}
	}
	if err = target.RecordChange(prior.Stamp(), op.Stamp); err != nil {
		return Operation{}, err
	}
	op.Deadline = 0
	op.Reason, op.Finished = reason, now
	if _, err = tx.Exec("UPDATE operations SET state=?,revision=?,digest=?,deadline=0,previous=NULL,finished_at=?,reason=?,restarting=? WHERE id=?", op.State, op.Revision, op.Digest, now, reason, op.Restarting, id); err != nil {
		return Operation{}, err
	}
	return op, tx.Commit()
}
