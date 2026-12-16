package contextengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"kn.local/contextpolicy"
)

const maxResponseBytes = 8 << 10

type Hit struct {
	Source
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

type RecallResult struct {
	Hits      []Hit `json:"hits"`
	Truncated bool  `json:"truncated,omitempty"`
}

type Output struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Next int    `json:"next"`
	EOF  bool   `json:"eof"`
}

type ResumeResult struct {
	Through   int64    `json:"through"`
	Sources   []Source `json:"sources"`
	Truncated bool     `json:"truncated,omitempty"`
}

type Stats struct {
	Sources int   `json:"sources"`
	Bytes   int64 `json:"bytes"`
}

func (s *Store) Recall(ctx context.Context, session, query string, tokens int) (RecallResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out := RecallResult{Hits: []Hit{}}
	expr, err := matchExpression(query)
	if err != nil {
		return out, err
	}
	budget, err := responseBudget(tokens, 800)
	if err != nil {
		return out, err
	}
	if err := s.CheckSession(ctx, session); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT o.id, o.label, o.size, c.start_byte, c.end_byte, snippet(chunks_fts, 0, '', '', ' … ', 24)
FROM chunks_fts JOIN chunks c ON c.id = chunks_fts.rowid
JOIN outputs o ON o.seq = c.output_seq JOIN sessions s ON s.id = o.session_id
WHERE chunks_fts MATCH ? AND s.id = ? AND s.worktree = ? AND s.expires_at > ?
ORDER BY bm25(chunks_fts), o.seq DESC, c.start_byte LIMIT 9`, expr, session, s.worktree, time.Now().Unix())
	if err != nil {
		return out, err
	}
	defer rows.Close()

	// Reserve room for the truncation signal before adding any hits.
	out.Truncated = true
	for rows.Next() {
		var hit Hit
		if err := rows.Scan(&hit.ID, &hit.Label, &hit.Bytes, &hit.Start, &hit.End, &hit.Text); err != nil {
			return out, err
		}
		if len(out.Hits) == 8 {
			return out, nil
		}
		original := hit.Text
		hit.Text = utf8Prefix(original, 512)
		out.Hits = append(out.Hits, hit)
		if !fits(out, budget) {
			out.Hits[len(out.Hits)-1].Text = ""
			if fits(out, budget) {
				n := matchingPrefix(hit.Text, func(prefix string) bool {
					out.Hits[len(out.Hits)-1].Text = prefix
					return fits(out, budget)
				})
				out.Hits[len(out.Hits)-1].Text = hit.Text[:n]
			} else {
				out.Hits = out.Hits[:len(out.Hits)-1]
			}
			return out, nil
		}
	}
	out.Truncated = false
	return out, rows.Err()
}

func matchExpression(query string) (string, error) {
	if len(query) > 1024 || !utf8.ValidString(query) {
		return "", errors.New("context query must be UTF-8 and at most 1024 bytes")
	}
	terms := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	if len(terms) == 0 || len(terms) > 16 {
		return "", errors.New("context query requires 1 to 16 search terms")
	}
	for i, term := range terms {
		terms[i] = `"` + term + `"`
	}
	return strings.Join(terms, " OR "), nil
}

func (s *Store) Read(ctx context.Context, session, id string, offset, tokens int) (Output, error) {
	if offset < 0 || offset > MaxInputBytes {
		return Output{}, errors.New("context offset is outside the source range")
	}
	budget, err := responseBudget(tokens, 800)
	if err != nil {
		return Output{}, err
	}
	var total int
	var data string
	err = s.db.QueryRowContext(ctx, `SELECT o.size, substr(cast(o.body AS blob), ?, ?)
FROM outputs o JOIN sessions s ON s.id = o.session_id
WHERE o.id = ? AND s.id = ? AND s.worktree = ? AND s.expires_at > ?`,
		offset+1, maxResponseBytes, id, session, s.worktree, time.Now().Unix()).Scan(&total, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Output{}, ErrNotFound
	}
	if err != nil {
		return Output{}, err
	}
	if offset > total || (offset < total && !utf8.RuneStart(data[0])) {
		return Output{}, errors.New("context offset must be a UTF-8 boundary within the source")
	}
	out := Output{ID: id, Next: offset, EOF: offset == total}
	n := matchingPrefix(data, func(prefix string) bool {
		out.Text = prefix
		out.Next = offset + len(prefix)
		out.EOF = out.Next == total
		return fits(out, budget)
	})
	out.Text, out.Next = data[:n], offset+n
	out.EOF = out.Next == total
	return out, nil
}

func (s *Store) Resume(ctx context.Context, session string, tokens int) (ResumeResult, error) {
	out := ResumeResult{Sources: []Source{}, Truncated: true}
	budget, err := responseBudget(tokens, 400)
	if err != nil {
		return out, err
	}
	if err := s.CheckSession(ctx, session); err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT count(*) OVER (), o.id, o.label, o.size FROM outputs o JOIN sessions s ON s.id = o.session_id
WHERE s.id = ? AND s.worktree = ? AND s.expires_at > ? ORDER BY o.seq DESC LIMIT 9`,
		session, s.worktree, time.Now().Unix())
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var count int64
		var src Source
		if err := rows.Scan(&count, &src.ID, &src.Label, &src.Bytes); err != nil {
			return out, err
		}
		if out.Through == 0 {
			out.Through = count
		}
		if len(out.Sources) == 8 {
			return out, nil
		}
		out.Sources = append(out.Sources, src)
		if !fits(out, budget) {
			out.Sources[len(out.Sources)-1].Label = ""
			if !fits(out, budget) {
				out.Sources = out.Sources[:len(out.Sources)-1]
			}
			return out, nil
		}
	}
	out.Truncated = false
	return out, rows.Err()
}

func (s *Store) Stats(ctx context.Context, session string) (Stats, error) {
	var stats Stats
	err := s.db.QueryRowContext(ctx, `
SELECT count(o.seq), coalesce(sum(o.size), 0)
FROM sessions s LEFT JOIN outputs o ON o.session_id = s.id
WHERE s.id = ? AND s.worktree = ? AND s.expires_at > ? GROUP BY s.id`,
		session, s.worktree, time.Now().Unix()).Scan(&stats.Sources, &stats.Bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return stats, ErrNotFound
	}
	return stats, err
}

func responseBudget(requested, ceiling int) (int, error) {
	if requested == 0 {
		return ceiling, nil
	}
	if requested < 64 {
		return 0, errors.New("context response budget must be at least 64 estimated tokens")
	}
	return min(requested, ceiling), nil
}

func fits(value any, tokens int) bool {
	b, err := json.Marshal(value)
	return err == nil && len(b) <= maxResponseBytes && contextpolicy.Estimate(string(b)) <= tokens
}

func utf8Prefix(s string, size int) string {
	if len(s) <= size {
		return s
	}
	for !utf8.RuneStart(s[size]) {
		size--
	}
	return s[:size]
}

func matchingPrefix(text string, fits func(string) bool) int {
	// Range yields rune boundaries even if the SQL byte window cut the last rune.
	valid := len(text)
	for i, r := range text {
		if r == utf8.RuneError {
			_, size := utf8.DecodeRuneInString(text[i:])
			if size == 1 {
				valid = i
				break
			}
		}
	}
	low, high := 0, valid
	for low < high {
		mid := low + (high-low+1)/2
		if fits(utf8Prefix(text[:valid], mid)) {
			low = mid
		} else {
			high = mid - 1
		}
	}
	return len(utf8Prefix(text[:valid], low))
}
