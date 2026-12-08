package journal

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Login sessions live in the journal's database so they survive restarts and
// self-upgrades. Only a hash of each session token is stored.

const sessionsSchema = `
CREATE TABLE IF NOT EXISTS sessions (
	token_hash BLOB PRIMARY KEY,
	cred_hash  BLOB NOT NULL,
	created_at INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL
);
`

// Session is a stored login session.
type Session struct {
	TokenHash []byte // SHA-256 of the cookie's token
	CredHash  []byte // which credentials it was created with
	CreatedAt time.Time
	LastSeen  time.Time
}

// PutSession stores a new session.
func (j *Journal) PutSession(s Session) error {
	_, err := j.db.Exec(`INSERT INTO sessions(token_hash, cred_hash, created_at, last_seen) VALUES (?, ?, ?, ?)`,
		s.TokenHash, s.CredHash, s.CreatedAt.UnixMilli(), s.LastSeen.UnixMilli())
	if err != nil {
		return fmt.Errorf("journal: put session: %w", err)
	}
	return nil
}

// GetSession returns the session with tokenHash; ok is false if there is none.
func (j *Journal) GetSession(tokenHash []byte) (s Session, ok bool, err error) {
	var created, seen int64
	err = j.db.QueryRow(`SELECT cred_hash, created_at, last_seen FROM sessions WHERE token_hash = ?`, tokenHash).
		Scan(&s.CredHash, &created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return s, false, nil
	}
	if err != nil {
		return s, false, fmt.Errorf("journal: get session: %w", err)
	}
	s.TokenHash = tokenHash
	s.CreatedAt, s.LastSeen = time.UnixMilli(created), time.UnixMilli(seen)
	return s, true, nil
}

// TouchSession records that the session was used at t.
func (j *Journal) TouchSession(tokenHash []byte, t time.Time) error {
	if _, err := j.db.Exec(`UPDATE sessions SET last_seen = ? WHERE token_hash = ?`, t.UnixMilli(), tokenHash); err != nil {
		return fmt.Errorf("journal: touch session: %w", err)
	}
	return nil
}

// DeleteSession removes a session.
func (j *Journal) DeleteSession(tokenHash []byte) error {
	if _, err := j.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash); err != nil {
		return fmt.Errorf("journal: delete session: %w", err)
	}
	return nil
}

// PurgeSessions removes sessions last used before idleBefore and those made
// with credentials other than credHash. It returns how many it removed.
func (j *Journal) PurgeSessions(credHash []byte, idleBefore time.Time) (int64, error) {
	res, err := j.db.Exec(`DELETE FROM sessions WHERE last_seen < ? OR cred_hash != ?`, idleBefore.UnixMilli(), credHash)
	if err != nil {
		return 0, fmt.Errorf("journal: purge sessions: %w", err)
	}
	return res.RowsAffected()
}
