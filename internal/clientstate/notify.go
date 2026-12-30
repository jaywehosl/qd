package clientstate

import "github.com/jaywehosl/qd/internal/fault"

type Notification struct {
	ID       int    `json:"id"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
	TS       int64  `json:"ts"`
	Read     bool   `json:"read"`
}

const notificationCap = 20

func (d *DB) Notify(severity, text string, now int64) error {
	if severity == "info" {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if fault.Code(text).Client() {
		result, err := tx.Exec(`UPDATE notifications SET ts=CASE WHEN read=0 THEN ? ELSE ts END
			WHERE id=(SELECT MAX(id) FROM notifications) AND text=? AND severity=? AND ts>? AND ts<=?`, now, text, severity, now-300000, now)
		if err != nil {
			return err
		}
		if n, e := result.RowsAffected(); e != nil {
			return e
		} else if n > 0 {
			return tx.Commit()
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO notifications (severity, text, ts, read) VALUES (?, ?, ?, 0)`,
		severity, text, now); err != nil {
		return err
	}
	_, err = tx.Exec(
		`DELETE FROM notifications WHERE severity = 'info' OR id NOT IN (
			SELECT id FROM notifications WHERE severity != 'info' ORDER BY id DESC LIMIT ?)`, notificationCap)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) Notifications() ([]Notification, int, error) {
	rows, err := d.sql.Query(
		`SELECT id, severity, text, ts, read FROM notifications WHERE severity != 'info' ORDER BY id DESC LIMIT ?`, notificationCap)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []Notification{}
	unread := 0
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Severity, &n.Text, &n.TS, &n.Read); err != nil {
			return nil, 0, err
		}
		if !n.Read {
			unread++
		}
		out = append(out, n)
	}
	return out, unread, rows.Err()
}

func (d *DB) MarkRead(id int) error {
	if id == 0 {
		_, err := d.sql.Exec(`UPDATE notifications SET read = 1`)
		return err
	}
	_, err := d.sql.Exec(`UPDATE notifications SET read = 1 WHERE id = ?`, id)
	return err
}

func (d *DB) DismissNotification(id int) error {
	_, err := d.sql.Exec(`DELETE FROM notifications WHERE id = ?`, id)
	return err
}

func (d *DB) ClearNotifications() error {
	_, err := d.sql.Exec(`DELETE FROM notifications`)
	return err
}
