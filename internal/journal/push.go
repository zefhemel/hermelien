package journal

import (
	"fmt"
	"time"
)

// Web Push subscriptions live in the journal's database, next to the login
// sessions: one row per push endpoint, at most one per device.

const pushSchema = `
CREATE TABLE IF NOT EXISTS push_subscriptions (
	endpoint   TEXT PRIMARY KEY,
	p256dh     BLOB NOT NULL,
	auth       BLOB NOT NULL,
	device     TEXT NOT NULL DEFAULT '',
	origin     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
`

// PushSubscription is a stored Web Push subscription.
type PushSubscription struct {
	Endpoint  string
	P256DH    []byte // the user agent's P-256 public key (65 bytes)
	Auth      []byte // the 16-byte authentication secret
	Device    string // the device cookie it was stored from; "" if none
	Origin    string // the page origin it was made on
	CreatedAt time.Time
}

// PutPushSubscription stores s, replacing the row with the same endpoint (but
// keeping its first created_at) and, when s.Device is set, every other row of
// that device.
func (j *Journal) PutPushSubscription(s PushSubscription) error {
	tx, err := j.db.Begin()
	if err != nil {
		return fmt.Errorf("journal: put push subscription: %w", err)
	}
	defer tx.Rollback()
	if s.Device != "" {
		if _, err := tx.Exec(`DELETE FROM push_subscriptions WHERE device = ? AND endpoint != ?`, s.Device, s.Endpoint); err != nil {
			return fmt.Errorf("journal: put push subscription: %w", err)
		}
	}
	if _, err := tx.Exec(`
INSERT INTO push_subscriptions(endpoint, p256dh, auth, device, origin, created_at) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(endpoint) DO UPDATE SET p256dh = excluded.p256dh, auth = excluded.auth,
	device = excluded.device, origin = excluded.origin`,
		s.Endpoint, s.P256DH, s.Auth, s.Device, s.Origin, s.CreatedAt.UnixMilli()); err != nil {
		return fmt.Errorf("journal: put push subscription: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal: put push subscription: %w", err)
	}
	return nil
}

// DeletePushSubscription removes the subscription with endpoint and reports
// whether there was one.
func (j *Journal) DeletePushSubscription(endpoint string) (bool, error) {
	res, err := j.db.Exec(`DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	if err != nil {
		return false, fmt.Errorf("journal: delete push subscription: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("journal: delete push subscription: %w", err)
	}
	return n > 0, nil
}

// PushSubscriptions returns every subscription, oldest first.
func (j *Journal) PushSubscriptions() ([]PushSubscription, error) {
	rows, err := j.db.Query(`SELECT endpoint, p256dh, auth, device, origin, created_at FROM push_subscriptions ORDER BY created_at, endpoint`)
	if err != nil {
		return nil, fmt.Errorf("journal: push subscriptions: %w", err)
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var s PushSubscription
		var created int64
		if err := rows.Scan(&s.Endpoint, &s.P256DH, &s.Auth, &s.Device, &s.Origin, &created); err != nil {
			return nil, fmt.Errorf("journal: push subscriptions: %w", err)
		}
		s.CreatedAt = time.UnixMilli(created)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: push subscriptions: %w", err)
	}
	return out, nil
}
