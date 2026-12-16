package contextengine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"kn.local/contextpolicy"
)

const chunkBytes = 2048

type Source struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	Bytes int    `json:"bytes"`
}

func (s *Store) Index(ctx context.Context, session, label, body, eventKey string) (Source, error) {
	if len(body) == 0 || len(body) > MaxInputBytes || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return Source{}, errors.New("context input must be UTF-8 text between 1 byte and 4 MiB without NUL")
	}
	if len(label) > 160 || !utf8.ValidString(label) || strings.ContainsFunc(label, unicode.IsControl) {
		return Source{}, errors.New("context label must be UTF-8 with at most 160 bytes and no control characters")
	}
	// Reject the input as a unit so neither the original nor parts of a detected secret
	// become searchable. Event keys are operator-provided identifiers, not payloads.
	if len(eventKey) > 80 || strings.ContainsFunc(eventKey, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.", r)
	}) {
		return Source{}, errors.New("invalid context event key")
	}
	if len(contextpolicy.ScanSecrets(map[string]string{"label": label, "body": body, "event_key": eventKey}, nil)) != 0 {
		return Source{}, errors.New("context capture rejected by the secret scanner")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Source{}, err
	}
	defer tx.Rollback()

	now := time.Now()
	if err := s.checkSession(ctx, tx, session, now); err != nil {
		return Source{}, err
	}
	if eventKey != "" {
		var existing Source
		var sameBody bool
		err := tx.QueryRowContext(ctx, `SELECT id, label, size, body = ? FROM outputs
		    WHERE session_id = ? AND event_key = ?`, body, session, eventKey).
			Scan(&existing.ID, &existing.Label, &existing.Bytes, &sameBody)
		if err == nil {
			if !sameBody || existing.Label != label {
				return Source{}, errors.New("context event key already used for different content")
			}
			return existing, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Source{}, err
		}
	}
	if err := expire(ctx, tx, now); err != nil {
		return Source{}, err
	}

	var used int64
	var sources int
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(sum(size), 0), count(*) FROM outputs").Scan(&used, &sources); err != nil {
		return Source{}, err
	}
	if used+int64(len(body)) > maxProfileBytes || sources >= maxProfileSources {
		return Source{}, errors.New("context profile has reached its stored output quota")
	}

	source := Source{ID: rand.Text(), Label: label, Bytes: len(body)}
	result, err := tx.ExecContext(ctx, `INSERT INTO outputs(id, session_id, event_key, label, body, size, created_at)
	    VALUES (?, ?, nullif(?, ''), ?, ?, ?, ?)`, source.ID, session, eventKey, label, body, len(body), now.Unix())
	if err != nil {
		return Source{}, err
	}
	seq, err := result.LastInsertId()
	if err != nil {
		return Source{}, err
	}
	if err := indexChunks(ctx, tx, seq, body); err != nil {
		return Source{}, err
	}
	return source, tx.Commit()
}

func indexChunks(ctx context.Context, tx *sql.Tx, seq int64, body string) error {
	for start := 0; start < len(body); {
		end := min(start+chunkBytes, len(body))
		if end < len(body) {
			if line := strings.LastIndexByte(body[start:end], '\n'); line >= chunkBytes/2 {
				end = start + line + 1
			} else {
				for !utf8.RuneStart(body[end]) {
					end--
				}
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO chunks(output_seq, start_byte, end_byte)
		    VALUES (?, ?, ?)`, seq, start, end)
		if err != nil {
			return err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO chunks_fts(rowid, body) VALUES (?, ?)", id, body[start:end]); err != nil {
			return err
		}
		start = end
	}
	return nil
}
