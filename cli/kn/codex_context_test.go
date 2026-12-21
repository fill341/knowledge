package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"kn.local/contextengine"
	"kn.local/kclient"
)

func TestCodexHookRestoresSameSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Chdir(dir)
	if output, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", output, err)
	}
	ctx := t.Context()
	root := kclient.WorktreeRoot("")
	var out bytes.Buffer
	run := func(event map[string]any) string {
		t.Helper()
		event["cwd"] = root
		event["session_id"] = "codex-fixture-thread"
		body, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := codexHook(ctx, "codex@test", []string{"--worktree", root}, bytes.NewReader(body), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := run(map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	failure := map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "call_1", "tool_response": "Process exited with code 7\nОшибка сборки\n"}
	for range 2 {
		if got := run(failure); got != "" {
			t.Fatalf("capture altered a tool response: %s", got)
		}
	}
	recovered := run(map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
	store, err := contextengine.Open(ctx, "codex@test", root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, err := store.CodexSession(ctx, "codex-fixture-thread")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, id) || !strings.Contains(recovered, id) || !strings.Contains(recovered, "kn_resume") || strings.Contains(recovered, "Ошибка") {
		t.Fatalf("unexpected startup/compact output: %s / %s", first, recovered)
	}
	hits, err := store.Recall(ctx, id, "Ошибка", 0)
	if err != nil || len(hits.Hits) != 1 || !strings.Contains(hits.Hits[0].Text, "code 7") {
		t.Fatalf("failed to restore deduplicated error: %+v %v", hits, err)
	}
}

func TestCodexWorkspaceIsExplicitAndExact(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Chdir(dir)
	root := kclient.ContextRoot("", true)
	if root == "" || kclient.ContextRoot("", false) != "" {
		t.Fatal("expected a non-Git directory with opt-in context only")
	}
	var out bytes.Buffer
	run := func(cwd string, args ...string) string {
		t.Helper()
		body, err := json.Marshal(codexEvent{Name: "SessionStart", Session: "workspace-test", CWD: cwd})
		if err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := codexHook(t.Context(), "codex@test", append([]string{"--worktree", root}, args...), bytes.NewReader(body), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if run(root) != "" || run(root, "--workspace") == "" {
		t.Fatal("workspace capture must require explicit opt-in")
	}
	child := t.TempDir()
	if run(child, "--workspace") != "" {
		t.Fatal("accepted event from another directory")
	}
	if output, err := exec.Command("git", "init", "-q", "nested").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", output, err)
	}
	t.Chdir("nested")
	if run(root, "--workspace") != "" || kclient.ContextRoot("", true) != "" {
		t.Fatal("nested repository inherited workspace access")
	}
}
