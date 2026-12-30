package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

func identity(value string) string {
	if id, err := uuid.Parse(value); err == nil && id != uuid.Nil {
		return id.String()
	}
	return uuid.NewString()
}

func legacyID(key, table string, id int, secret string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("qd/%s/%s/%d/%s", key, table, id, secret)))
	var value uuid.UUID
	copy(value[:], sum[:])
	value[6] = value[6]&0x0f | 0x80
	value[8] = value[8]&0x3f | 0x80
	return value.String()
}

func (d *DB) assignIDs() error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var key string
	if err := tx.QueryRow("SELECT key FROM network WHERE id=1").Scan(&key); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, table := range []string{"nodes", "entrypoints", "groups", "clients", "dns_records"} {
		col := "''"
		if table == "nodes" || table == "clients" {
			col = "uuid"
		}
		missing := map[int]string{}
		if err := scan(tx, "SELECT id,"+col+" FROM "+table+" WHERE uid=''", func(r *sql.Rows) error {
			var id int
			var secret string
			if err := r.Scan(&id, &secret); err != nil {
				return err
			}
			missing[id] = legacyID(key, table, id, secret)
			return nil
		}); err != nil {
			return err
		}
		for id, uid := range missing {
			if _, err := tx.Exec("UPDATE "+table+" SET uid=? WHERE id=?", uid, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_" + table + "_uid ON " + table + "(uid) WHERE uid<>''"); err != nil {
			return err
		}
	}
	return tx.Commit()
}
