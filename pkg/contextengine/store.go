// Package contextengine stores ephemeral, untrusted tool output for a local worktree session.
package contextengine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	MaxInputBytes      = 4 << 20
	maxProfileBytes    = 512 << 20
	maxProfileSources  = 20_000
	maxProfileSessions = 1_000
	retention          = 7 * 24 * time.Hour
)

var ErrNotFound = errors.New("context session or source not found in this worktree")

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    worktree TEXT NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS outputs (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    event_key TEXT,
    label TEXT NOT NULL,
    body TEXT NOT NULL,
    size INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE (session_id, event_key)
);
CREATE INDEX IF NOT EXISTS outputs_session ON outputs(session_id, seq DESC);

CREATE TABLE IF NOT EXISTS chunks (
    id INTEGER PRIMARY KEY,
    output_seq INTEGER NOT NULL REFERENCES outputs(seq) ON DELETE CASCADE,
    start_byte INTEGER NOT NULL,
    end_byte INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS chunks_output ON chunks(output_seq);
CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(body, tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS chunks_delete AFTER DELETE ON chunks BEGIN
    DELETE FROM chunks_fts WHERE rowid = OLD.id;
END;
`

type Store struct {
	db       *sql.DB
	worktree string
}

// Open uses a private, per-profile SQLite database. worktree is a canonical identity
// supplied by the local caller, never by a tool argument.
func Open(ctx context.Context, profile, worktree string) (*Store, error) {
	root, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return open(ctx, filepath.Join(root, "kn", "context"), profile, worktree)
}

func open(ctx context.Context, root, profile, worktree string) (*Store, error) {
	if profile == "" || worktree == "" {
		return nil, errors.New("context requires a local profile and Git worktree")
	}
	hash := sha256.Sum256([]byte(profile))
	dir := filepath.Join(root, hex.EncodeToString(hash[:]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := checkPrivate(dir, true); err != nil {
		return nil, err
	}

	path := filepath.Join(dir, "context.sqlite")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	switch {
	case err == nil:
		if err := file.Close(); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrExist):
		return nil, err
	}
	if err := checkPrivate(path, false); err != nil {
		return nil, err
	}

	dbURL := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	params := url.Values{
		"_pragma": {"busy_timeout(3000)", "foreign_keys(ON)", "journal_mode(WAL)", "secure_delete(ON)"},
		"_txlock": {"immediate"},
	}
	dbURL.RawQuery = params.Encode()
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initSchema(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize context store: %w", err)
	}
	return &Store{db: db, worktree: worktree}, nil
}

func checkPrivate(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 || (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return errors.New("context storage requires private files and directories")
	}
	return nil
}

func initSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err := tx.ExecContext(ctx, schema); err != nil {
			return err
		}
		fallthrough
	case 1:
		if _, err := tx.ExecContext(ctx, "INSERT INTO chunks_fts(chunks_fts, rank) VALUES ('secure-delete', 1)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 2"); err != nil {
			return err
		}
		fallthrough
	case 2:
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS codex_sessions (
		    worktree TEXT NOT NULL, host_id TEXT NOT NULL,
		    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		    PRIMARY KEY(worktree, host_id)
		)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version = 3"); err != nil {
			return err
		}
	case 3:
	default:
		return fmt.Errorf("unsupported context database version %d", version)
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Start(ctx context.Context) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now()
	if err := expire(ctx, tx, now); err != nil {
		return "", err
	}
	id, err := s.start(ctx, tx, now)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (s *Store) start(ctx context.Context, tx *sql.Tx, now time.Time) (string, error) {
	var sessions int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		return "", err
	}
	if sessions >= maxProfileSessions {
		return "", errors.New("context profile has reached its session quota")
	}
	id := rand.Text()
	_, err := tx.ExecContext(ctx, "INSERT INTO sessions VALUES (?, ?, ?)", id, s.worktree, now.Add(retention).Unix())
	return id, err
}

// CodexSession maps the host's session ID to a random local session reference.
// The lookup and creation are atomic across independently invoked hooks.
func (s *Store) CodexSession(ctx context.Context, hostID string) (string, error) {
	if hostID == "" || len(hostID) > 160 {
		return "", errors.New("invalid Codex session ID")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	now := time.Now()
	var id string
	err = tx.QueryRowContext(ctx, `
SELECT c.session_id FROM codex_sessions c JOIN sessions s ON s.id = c.session_id
WHERE c.worktree = ? AND c.host_id = ? AND s.expires_at > ?`, s.worktree, hostID, now.Unix()).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err := expire(ctx, tx, now); err != nil {
		return "", err
	}
	id, err = s.start(ctx, tx, now)
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO codex_sessions VALUES (?, ?, ?)", s.worktree, hostID, id); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) CheckSession(ctx context.Context, session string) error {
	return s.checkSession(ctx, s.db, session, time.Now())
}

func (s *Store) checkSession(ctx context.Context, q querier, session string, now time.Time) error {
	var exists bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions
	    WHERE id = ? AND worktree = ? AND expires_at > ?)`, session, s.worktree, now.Unix()).Scan(&exists)
	if err == nil && !exists {
		return ErrNotFound
	}
	return err
}

func expire(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now.Unix())
	return err
}

func (s *Store) Purge(ctx context.Context, session string) error {
	// Purge includes expired sessions in this worktree.
	result, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE id = ? AND worktree = ?", session, s.worktree)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
