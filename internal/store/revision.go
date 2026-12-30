package store

func (d *DB) RetirementMatches(id int, uid, uuid, ref, network string) bool {
	if id <= 0 || uid == "" || uuid == "" || ref == "" || network == "" {
		return false
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	local := &DB{tx: tx}
	var ok bool
	if tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM nodes WHERE id=? AND uid=? AND uuid=? AND retired=1 AND enable=0 AND retirement_ref=?)
		AND NOT EXISTS(SELECT 1 FROM operations WHERE state='pending')`, id, uid, uuid, ref).Scan(&ok) != nil || !ok {
		return false
	}
	s, err := local.readSnapshot()
	return err == nil && s.NetworkID() == network
}

func (d *DB) SubscriptionVersion(self int) (int, bool, bool, error) {
	var revision int
	var pending, retired bool
	err := d.query().QueryRow(`SELECT COALESCE(MAX(number), 0),
		EXISTS(SELECT 1 FROM operations WHERE state='pending'),
		EXISTS(SELECT 1 FROM nodes WHERE id=? AND retired=1) FROM revisions`, self).Scan(&revision, &pending, &retired)
	return revision, pending, retired, err
}

func (d *DB) Version() (int, error) {
	var n int
	err := d.query().QueryRow(`SELECT COALESCE(MAX(number), 0) FROM revisions`).Scan(&n)
	return n, err
}

func (d *DB) Bump(now int64) (int, error) {
	if _, err := d.query().Exec(
		`INSERT INTO revisions (number, created_at)
		 SELECT COALESCE(MAX(number), 0) + 1, ? FROM revisions`, now); err != nil {
		return 0, err
	}
	return d.Version()
}

func (d *DB) Settle(number int, now int64) (int, error) {
	if number <= 0 {
		return d.Bump(now)
	}
	if _, err := d.query().Exec(
		`INSERT INTO revisions (number, created_at) VALUES (?, ?) ON CONFLICT(number) DO NOTHING`,
		number, now); err != nil {
		return 0, err
	}
	return d.Version()
}

func (d *DB) RecordChange(before, after Stamp) error {
	if after.Revision <= before.Revision || after.Digest == "" || before.Digest == "" {
		return nil
	}
	_, err := d.query().Exec("INSERT INTO changes(revision,digest,parent,parent_digest) VALUES(?,?,?,?)", after.Revision, after.Digest, before.Revision, before.Digest)
	return err
}

func (d *DB) DescendsFrom(head, base Stamp) (bool, error) {
	var found int
	err := d.query().QueryRow(`WITH RECURSIVE history(revision,digest) AS (
		VALUES (?,?) UNION ALL SELECT parent,parent_digest FROM changes c JOIN history h
		ON c.revision=h.revision AND c.digest=h.digest WHERE c.parent<c.revision AND c.parent>=?
	) SELECT EXISTS(SELECT 1 FROM history WHERE revision=? AND digest=?)`,
		head.Revision, head.Digest, base.Revision, base.Revision, base.Digest).Scan(&found)
	return found == 1, err
}
