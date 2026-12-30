package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
)

type RestoreResult struct {
	Ref      string `json:"ref"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	At       int64  `json:"at"`
	Finished int64  `json:"finished,omitempty"`
	Actor    string `json:"actor"`
	Device   string `json:"device,omitempty"`
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
}

type JournalEntry struct {
	RestoreResult
	Action    string       `json:"action"`
	Before    *Stamp       `json:"before,omitempty"`
	Discarded *Stamp       `json:"discarded,omitempty"`
	Details   []Difference `json:"details,omitempty"`
}

type transferDetails struct {
	Before  Stamp
	Target  Stamp
	Changes []Difference
}

func OperationRef(id string) string {
	sum := sha256.Sum256([]byte("qd-operation/" + id))
	return hex.EncodeToString(sum[:16])
}

func (s *Snapshot) actorTag(uid string) string {
	for _, c := range s.Clients {
		if c.UID == uid {
			return c.Tag
		}
	}
	return ""
}

func (s *Snapshot) briefChanges(next *Snapshot) []Difference {
	return differences(s.entities(), next.entities(), 5)
}

func (s *Snapshot) editDetails(next *Snapshot) string {
	raw, _ := json.Marshal(s.briefChanges(next))
	return string(raw)
}

const transfers = `SELECT o.id,o.state,o.reason,o.created_at,o.finished_at,COALESCE(NULLIF(o.actor_tag,''),c.tag,''),
 o.device,o.revision,o.digest,o.kind,`

const transferSource = ` FROM operations o LEFT JOIN clients c ON c.uid=o.actor `

func journalRow(scan func(...any) error) (JournalEntry, error) {
	var e JournalEntry
	var base Stamp
	var id, details string
	err := scan(&id, &e.State, &e.Reason, &e.At, &e.Finished, &e.Actor, &e.Device, &e.Revision, &e.Digest, &e.Action, &details, &base.Revision, &base.Digest)
	if err != nil {
		return e, err
	}
	e.Ref = OperationRef(id)
	if base.Digest != "" {
		e.Before = &base
	}
	if details == "" {
		return e, nil
	}
	if e.Action == "restore" || e.Action == "sync" {
		var delta transferDetails
		if err = json.Unmarshal([]byte(details), &delta); err != nil {
			return e, err
		}
		e.Before, e.Details = &delta.Before, delta.Changes
		if e.State == Reverted {
			e.Discarded = &delta.Target
		}
	} else {
		err = json.Unmarshal([]byte(details), &e.Details)
	}
	return e, err
}

func (d *DB) LastRestore() *RestoreResult {
	row := d.query().QueryRow(transfers + "'',0,''" + transferSource + "WHERE o.kind='restore' ORDER BY o.rowid DESC LIMIT 1")
	entry, err := journalRow(row.Scan)
	if err != nil {
		return nil
	}
	return &entry.RestoreResult
}

func (d *DB) Journal() ([]JournalEntry, error) {
	out := []JournalEntry{}
	err := scan(d.query(), transfers+`o.details,COALESCE(p.parent,0),COALESCE(p.parent_digest,'')`+transferSource+`
		LEFT JOIN changes p ON p.revision=o.revision AND p.digest=o.digest
		UNION ALL
		SELECT e.id,'confirmed','',e.created_at,e.created_at,e.actor,e.device,e.revision,c.digest,e.action,e.details,c.parent,c.parent_digest
		FROM edits e JOIN changes c ON c.revision=e.revision ORDER BY 8 DESC LIMIT 30`, func(rows *sql.Rows) error {
		e, err := journalRow(rows.Scan)
		if err == nil {
			out = append(out, e)
		}
		return err
	})
	return out, err
}
