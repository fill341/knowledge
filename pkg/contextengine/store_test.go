package contextengine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSessionCaptureSearchResumeAndPurge(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := open(ctx, dir, "personal", "/worktree/a")
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("вывод сборки\n", 300) + "Контрольная ошибка karpov.\n"
	src, err := store.Index(ctx, session, "проверка", body, "tool.1")
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := store.Index(ctx, session, "проверка", body, "tool.1")
	if err != nil || duplicate != src {
		t.Fatalf("retry stored a different source: %+v %v", duplicate, err)
	}
	if _, err := store.Index(ctx, session, "проверка", "different", "tool.1"); err == nil {
		t.Fatal("event accepted different content")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = open(ctx, dir, "personal", "/worktree/a")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	recall, err := store.Recall(ctx, session, "контрольная karpov", 0)
	if err != nil || len(recall.Hits) != 1 || recall.Hits[0].ID != src.ID {
		t.Fatalf("recall after reopen: %+v %v", recall, err)
	}

	var restored strings.Builder
	for offset := 0; ; {
		out, err := store.Read(ctx, session, src.ID, offset, 64)
		if err != nil || !utf8.ValidString(out.Text) || !fits(out, 64) {
			t.Fatalf("read at %d: %+v %v", offset, out, err)
		}
		restored.WriteString(out.Text)
		if out.EOF {
			break
		}
		if out.Next <= offset {
			t.Fatal("read did not advance")
		}
		offset = out.Next
	}
	if restored.String() != body {
		t.Fatal("byte ranges did not reconstruct output")
	}
	if _, err := store.Read(ctx, session, src.ID, 1, 0); err == nil {
		t.Fatal("accepted a byte offset inside a rune")
	}
	resume, err := store.Resume(ctx, session, 64)
	if err != nil || len(resume.Sources) != 1 || resume.Sources[0].ID != src.ID || !fits(resume, 64) {
		t.Fatalf("resume: %+v %v", resume, err)
	}
	stats, err := store.Stats(ctx, session)
	if err != nil || stats.Sources != 1 || stats.Bytes != int64(len(body)) {
		t.Fatalf("stats: %+v %v", stats, err)
	}
	if err := store.Purge(ctx, session); err != nil {
		t.Fatal(err)
	}
	expectMissing(t, store.CheckSession(ctx, session))
	var chunks int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM chunks_fts").Scan(&chunks); err != nil || chunks != 0 {
		t.Fatalf("purge left %d FTS rows: %v", chunks, err)
	}
}

func TestSessionIsolationAndSecretRejection(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store := testStore(t, ctx, dir, "personal", "/worktree/a")
	id, err := store.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	otherSession, err := store.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	src, err := store.Index(ctx, id, "source", "isolated search result", "")
	if err != nil {
		t.Fatal(err)
	}

	otherWorktree := testStore(t, ctx, dir, "personal", "/worktree/b")
	otherProfile := testStore(t, ctx, dir, "work", "/worktree/a")
	expectMissing(t, otherWorktree.CheckSession(ctx, id))
	expectMissing(t, otherProfile.CheckSession(ctx, id))
	_, err = store.Read(ctx, otherSession, src.ID, 0, 0)
	expectMissing(t, err)
	before, err := store.Recall(ctx, otherSession, "isolated", 0)
	if err != nil || len(before.Hits) != 0 {
		t.Fatalf("cross-session search returned %+v %v", before, err)
	}
	if _, err := store.Index(ctx, id, "", "-----BEGIN PRIVATE KEY-----", ""); err == nil {
		t.Fatal("accepted content with a secret marker")
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE sessions SET expires_at = ? WHERE id = ?", time.Now().Add(-time.Hour).Unix(), id); err != nil {
		t.Fatal(err)
	}
	_, err = store.Read(ctx, id, src.ID, 0, 0)
	expectMissing(t, err)
	if _, err := store.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var chunks int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM chunks_fts").Scan(&chunks); err != nil || chunks != 0 {
		t.Fatalf("retention left %d FTS rows: %v", chunks, err)
	}
}

func TestConcurrentRetriesUseOneSource(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	first := testStore(t, ctx, dir, "local", "/worktree/a")
	second := testStore(t, ctx, dir, "local", "/worktree/a")
	id, err := first.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		source Source
		err    error
	}
	out := make(chan result, 2)
	for _, store := range []*Store{first, second} {
		go func() {
			src, err := store.Index(ctx, id, "capture", "shared result", "same-event")
			out <- result{src, err}
		}()
	}
	a, b := <-out, <-out
	if a.err != nil || b.err != nil || a.source != b.source {
		t.Fatalf("concurrent retry diverged: %+v %+v", a, b)
	}
	stats, err := first.Stats(ctx, id)
	if err != nil || stats.Sources != 1 {
		t.Fatalf("concurrent retry stored extra outputs: %+v %v", stats, err)
	}
}

func testStore(t *testing.T, ctx context.Context, dir, profile, worktree string) *Store {
	t.Helper()
	store, err := open(ctx, dir, profile, worktree)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func expectMissing(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("wanted scoped not-found, got %v", err)
	}
}
