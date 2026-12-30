package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jaywehosl/qd/internal/fault"
	"github.com/jaywehosl/qd/internal/netstate"
)

type Edit struct {
	RestartFields string          `json:"-"`
	RetireUID     string          `json:"retireUid,omitempty"`
	ID            string          `json:"lease"`
	Base          Stamp           `json:"base"`
	Target        Stamp           `json:"target"`
	At            int64           `json:"at"`
	Device        string          `json:"device"`
	Action        string          `json:"action"`
	Body          json.RawMessage `json:"body"`
}

type Change struct {
	Ref    string `json:"ref"`
	Actor  string `json:"actor"`
	Device string `json:"device"`
	Action string `json:"action"`
	At     int64  `json:"at"`
}

func (s Stamp) EditBase() string {
	if s.Digest == "" {
		return ""
	}
	return strconv.Itoa(s.Revision) + "." + s.Digest
}

type PanelView struct {
	netstate.State
	EditBase string  `json:"editBase"`
	Blocked  []Block `json:"blocked"`
}

func (s *Snapshot) Rows(op string, stamp Stamp) any {
	base := stamp.EditBase()
	switch op {
	case "network.settings":
		return s.Settings
	case "nodes.list":
		rows := make([]struct {
			netstate.Node
			EditBase string `json:"editBase"`
		}, len(s.Nodes))
		for i, n := range s.Nodes {
			rows[i].Node, rows[i].EditBase = n, base
		}
		return rows
	case "panel.view":
		return PanelView{State: s.State, EditBase: base, Blocked: s.Blocked}
	case "entrypoints.list":
		return s.Entrypoints
	case "groups.list":
		return s.Groups
	case "clients.list":
		return s.Clients
	case "dns.records":
		rows := make([]struct {
			DNSRecord
			EditBase string `json:"editBase"`
		}, len(s.Records))
		for i, r := range s.Records {
			rows[i].DNSRecord, rows[i].EditBase = r, base
		}
		return rows
	}
	return nil
}

func (s *Snapshot) HasClient(id int, uid string) bool {
	for _, c := range s.Clients {
		if c.ID == id {
			return uid != "" && c.UID == uid
		}
	}
	return false
}

func (d *DB) EditResult(id string) (Stamp, error) {
	var s Stamp
	err := d.query().QueryRow("SELECT e.revision,c.digest FROM edits e JOIN changes c ON c.revision=e.revision WHERE e.id=?", id).Scan(&s.Revision, &s.Digest)
	return s, err
}

func (d *DB) RemovedNodes(base, head Stamp) (map[int][]string, error) {
	current, err := d.Snapshot()
	if err != nil {
		return nil, err
	}
	if current.Stamp() != head {
		return nil, fault.New(fault.Changed, "source changed")
	}
	known, err := d.DescendsFrom(head, base)
	if err != nil {
		return nil, err
	}
	out := map[int][]string{}
	if !known {
		return out, nil
	}
	err = scan(d.query(), "SELECT node_id,uid FROM removed_nodes WHERE revision>? AND revision<=?", func(row *sql.Rows) error {
		var id int
		var uid string
		if err := row.Scan(&id, &uid); err != nil {
			return err
		}
		if n := current.Node(id); n == nil || n.UID != uid {
			out[id] = append(out[id], uid)
		}
		return nil
	}, base.Revision, head.Revision)
	return out, err
}

func (d *DB) LastChange(revision int) *Change {
	var c Change
	var id string
	if err := d.query().QueryRow("SELECT id,actor,device,action,created_at FROM edits WHERE revision=?", revision).Scan(&id, &c.Actor, &c.Device, &c.Action, &c.At); err != nil {
		return nil
	}
	c.Ref = OperationRef(id)
	return &c
}

func mergeRow[T any](rows []T, id int, identify func(T) (int, string), body []byte, now int64, save func(T, int64) (int, error)) error {
	var row T
	var uid string
	if id != 0 {
		for _, v := range rows {
			if n, k := identify(v); n == id {
				row, uid = v, k
				break
			}
		}
		if uid == "" {
			return ErrNotFound
		}
	}
	if err := json.Unmarshal(body, &row); err != nil {
		return err
	}
	n, k := identify(row)
	if n != id || k == "" || id != 0 && k != uid {
		return fault.New(fault.Changed, "object identity changed")
	}
	_, err := save(row, now)
	return err
}

func (d *DB) mutate(before *Snapshot, edit Edit) error {
	var b struct {
		ID            int
		UID           string
		Group         int
		AddMembers    []int
		RemoveMembers []int
		Clients       []int
		ClientID      int
		Fingerprint   string
		Blocked       bool
	}
	if err := json.Unmarshal(edit.Body, &b); err != nil {
		return err
	}
	if edit.RetireUID != "" && (edit.Action != "nodes.save" || b.ID <= 0 || b.UID != edit.RetireUID) {
		return fault.New(fault.Identity, "unexpected retirement target")
	}
	if b.UID == "" && edit.Action != "network.settings.save" && edit.Action != "groups.members" {
		return errors.New("missing object identity")
	}
	if (edit.Action == "devices.block" || edit.Action == "devices.forget") && !before.HasClient(b.ClientID, b.UID) {
		return ErrNotFound
	}
	switch edit.Action {
	case "nodes.save":
		return mergeRow(before.Nodes, b.ID, func(n netstate.Node) (int, string) { return n.ID, n.UID }, edit.Body, edit.At, d.SavePanelNode)
	case "groups.save":
		if err := mergeRow(before.Groups, b.ID, func(g netstate.Group) (int, string) { return g.ID, g.UID }, edit.Body, edit.At, d.SaveGroup); err != nil {
			return err
		}
		if b.ID == 0 && len(b.AddMembers)+len(b.RemoveMembers) > 0 {
			return ErrNotFound
		}
		for _, id := range b.RemoveMembers {
			res, err := d.tx.Exec("UPDATE clients SET group_id=NULL WHERE id=? AND group_id=?", id, b.ID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return fault.New(fault.Changed, "group membership changed")
			}
		}
		return d.moveClients(b.ID, b.AddMembers)
	case "clients.save":
		return mergeRow(before.Clients, b.ID, func(c netstate.Client) (int, string) { return c.ID, c.UID }, edit.Body, edit.At, d.SaveClient)
	case "entrypoints.save":
		return mergeRow(before.Entrypoints, b.ID, func(e netstate.Entrypoint) (int, string) { return e.ID, e.UID }, edit.Body, edit.At, d.SaveEntrypoint)
	case "groups.members":
		if b.Group != 0 && before.Group(b.Group) == nil {
			return ErrNotFound
		}
		return d.moveClients(b.Group, b.Clients)
	case "nodes.delete":
		if n := before.Node(b.ID); n == nil || n.UID != b.UID {
			return ErrNotFound
		}
		return d.DeleteNode(b.ID)
	case "clients.delete":
		if !before.HasClient(b.ID, b.UID) {
			return ErrNotFound
		}
		return d.DeleteClient(b.ID)
	case "groups.delete":
		if g := before.Group(b.ID); g == nil || g.UID != b.UID {
			return ErrNotFound
		}
		return d.DeleteGroup(b.ID)
	case "entrypoints.delete":
		for _, e := range before.Entrypoints {
			if e.ID == b.ID && e.UID == b.UID {
				return d.DeleteEntrypoint(b.ID)
			}
		}
		return ErrNotFound
	case "network.settings.save":
		settings := before.Settings
		if err := json.Unmarshal(edit.Body, &settings); err != nil {
			return err
		}
		if err := settings.validateEdit(); err != nil {
			return err
		}
		return d.SaveNetworkSettings(settings)
	case "dns.records.save":
		return mergeRow(before.Records, b.ID, func(r DNSRecord) (int, string) { return r.ID, r.UID }, edit.Body, edit.At, func(r DNSRecord, _ int64) (int, error) {
			return d.SaveDNSRecord(r)
		})
	case "dns.records.delete":
		for _, r := range before.Records {
			if r.ID == b.ID && r.UID == b.UID {
				return d.DeleteDNSRecord(b.ID)
			}
		}
		return ErrNotFound
	case "devices.block":
		return d.BlockDevice(b.ClientID, b.Fingerprint, b.Blocked)
	case "devices.forget":
		_, err := d.ForgetDevice(b.ClientID, b.Fingerprint)
		return err
	}
	return fmt.Errorf("unknown change %q", edit.Action)
}

func (d *DB) moveClients(group int, ids []int) error {
	for _, id := range ids {
		res, err := d.tx.Exec("UPDATE clients SET group_id=NULLIF(?,0) WHERE id=?", group, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrNotFound
		}
	}
	return nil
}

func (s *Snapshot) Prepare(edit Edit, auth string) (*Snapshot, error) {
	db, err := Open(":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.sql.SetMaxOpenConns(1)
	if err = db.transact(func(d *DB) error { return s.write(d.tx, s.Revision) }); err != nil {
		return nil, err
	}
	return db.applyEdit(edit, auth, true)
}

func (d *DB) ApplyEdit(edit Edit, auth string) (*Snapshot, error) {
	return d.applyEdit(edit, auth, false)
}

func (d *DB) applyEdit(edit Edit, auth string, preview bool) (*Snapshot, error) {
	if id, err := uuid.Parse(edit.ID); err != nil || id == uuid.Nil || id.String() != edit.ID {
		return nil, errors.New("invalid change ID")
	}
	if id, err := uuid.Parse(edit.Device); err != nil || id == uuid.Nil || id.String() != edit.Device {
		return nil, errors.New("invalid panel ID")
	}
	var after *Snapshot
	err := d.transact(func(local *DB) error {
		if p, err := local.Pending(); err != nil {
			return err
		} else if p != nil {
			return fault.New(fault.Awaiting, "restore awaits confirmation")
		}
		before, err := local.readSnapshot()
		if err != nil {
			return err
		}
		actor := before.Admin(auth)
		if actor == "" || before.Stamp() != edit.Base {
			return fault.New(fault.Changed, "configuration changed or administrator unavailable")
		}
		if err = local.mutate(before, edit); err != nil {
			return err
		}
		if edit.RetireUID != "" {
			result, err := local.tx.Exec("UPDATE nodes SET retired=1,retirement_ref=? WHERE uid=? AND enable=0", edit.ID, edit.RetireUID)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return fault.New(fault.Identity, "retiring node is missing or still enabled")
			}
		}
		after, err = local.readSnapshot()
		if err != nil {
			return err
		}
		if err = after.Check(before.Key, auth); err != nil {
			return err
		}
		if after.Admin(auth) != actor {
			return fault.New(fault.OwnAccess, "this change would replace the current administrator")
		}
		if after.Stamp().Digest != edit.Base.Digest {
			after.Revision, err = local.Bump(time.Now().UnixMilli())
			if err != nil {
				return err
			}
			if err = local.RecordChange(edit.Base, after.Stamp()); err != nil {
				return err
			}
			if edit.Action == "nodes.delete" {
				for _, n := range before.Nodes {
					if after.Node(n.ID) != nil {
						continue
					}
					if _, err = local.tx.Exec("INSERT INTO removed_nodes(uid,node_id,revision) VALUES(?,?,?) ON CONFLICT(uid) DO UPDATE SET revision=excluded.revision", n.UID, n.ID, after.Revision); err != nil {
						return err
					}
				}
			}
			details := ""
			if !preview {
				details = before.editDetails(after)
			}
			if _, err = local.tx.Exec("INSERT INTO edits(revision,id,actor,device,action,created_at,details) VALUES(?,?,?,?,?,?,?)", after.Revision, edit.ID, before.actorTag(actor), edit.Device, edit.Action, edit.At, details); err != nil {
				return err
			}
		}
		if !preview && after.Stamp() != edit.Target {
			return fault.New(fault.Diverged, "node produced a different configuration, change cancelled")
		}
		return nil
	})
	return after, err
}
