package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kn.local/contextengine"
	"kn.local/kclient"
)

type codexEvent struct {
	Name      string          `json:"hook_event_name"`
	Session   string          `json:"session_id"`
	CWD       string          `json:"cwd"`
	Source    string          `json:"source"`
	Tool      string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	Response  json.RawMessage `json:"tool_response"`
}

func codexHook(ctx context.Context, profile string, args []string, in io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("local-context codex-hook", flag.ContinueOnError)
	root := flags.String("worktree", "", "authorized context root")
	workspace := flags.Bool("workspace", false, "use the exact non-Git directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *root == "" || flags.NArg() != 0 {
		return errors.New("codex-hook requires --worktree")
	}

	const maxEnvelope = contextengine.MaxInputBytes * 2
	raw, err := io.ReadAll(io.LimitReader(in, maxEnvelope+1))
	if err != nil || len(raw) > maxEnvelope {
		return nil
	}
	var event codexEvent
	if json.Unmarshal(raw, &event) != nil || event.Session == "" || !filepath.IsAbs(event.CWD) {
		return nil
	}
	if kclient.ContextRoot(event.CWD, *workspace) != *root || kclient.ContextRoot("", *workspace) != *root {
		return nil
	}
	if event.Name != "SessionStart" && (event.Name != "PostToolUse" || event.Tool != "Bash" || event.ToolUseID == "") {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	store, err := contextengine.Open(ctx, profile, *root)
	if err != nil {
		return errors.New("Knowledge could not open the local Codex context store")
	}
	defer store.Close()
	session, err := store.CodexSession(ctx, event.Session)
	if err != nil {
		return errors.New("Knowledge could not link the local Codex session")
	}

	if event.Name == "SessionStart" {
		hint := fmt.Sprintf("Knowledge local context session: %s. Pass this session ID to tools on the knowledge_context MCP server.", session)
		if event.Source == "compact" || event.Source == "resume" {
			hint += " Call kn_resume with this session ID to recover recent local output references."
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"hookSpecificOutput": map[string]string{
				"hookEventName":     "SessionStart",
				"additionalContext": hint,
			},
		})
	}

	body := string(event.Response)
	if len(body) == 0 || body == "null" {
		return nil
	}
	if body[0] == '"' && json.Unmarshal(event.Response, &body) != nil {
		return nil
	}
	key := fmt.Sprintf("codex.%x", sha256.Sum256([]byte(event.ToolUseID)))
	if _, err := store.Index(ctx, session, "Codex Bash result", body, key); err != nil {
		// Codex treats a nonzero exit as a non-blocking hook error. Keep payloads out of diagnostics.
		return errors.New("Knowledge did not save this Codex result (size, capture policy, quota or storage error)")
	}
	return nil
}

const codexConfigHeader = "# BEGIN Knowledge local context\n"
const codexConfigFooter = "# END Knowledge local context\n"

func codexSetup(profile string, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("local-context codex-setup", flag.ContinueOnError)
	workspace := flags.Bool("workspace", false, "use the exact non-Git directory")
	binDir := flags.String("bin-dir", "", "directory containing kn and kn-mcp")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected codex-setup arguments")
	}
	root := kclient.ContextRoot("", *workspace)
	if root == "" {
		if *workspace {
			return errors.New("--workspace requires a directory outside Git")
		}
		return errors.New("codex-setup requires a Git worktree or explicit --workspace")
	}
	if *binDir == "" {
		path, err := os.Executable()
		if err != nil {
			return err
		}
		*binDir = filepath.Dir(path)
	}
	dir, err := filepath.Abs(*binDir)
	if err != nil {
		return err
	}
	kn, mcp := filepath.Join(dir, "kn"), filepath.Join(dir, "kn-mcp")
	for _, bin := range []string{kn, mcp} {
		if info, err := os.Stat(bin); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("executable missing: %s (run make build or pass --bin-dir)", bin)
		}
	}
	configDir := filepath.Join(root, ".codex")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return err
	}
	path := filepath.Join(configDir, "config.toml")
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	hookCommand := shellQuote(kn) + " --as " + shellQuote(profile) + " local-context codex-hook --worktree " + shellQuote(root)
	extraArgs := ""
	if *workspace {
		hookCommand += " --workspace"
		extraArgs = `, "--codex-workspace"`
	}
	block := fmt.Sprintf(`%s[mcp_servers.knowledge_context]
command = %s
args = ["--codex-context-profile", %s, "--codex-worktree", %s%s]

[[hooks.SessionStart]]
matcher = "startup|resume|clear|compact|fork"

[[hooks.SessionStart.hooks]]
type = "command"
command = %s
timeout = 5

[[hooks.PostToolUse]]
matcher = "^Bash$"

[[hooks.PostToolUse.hooks]]
type = "command"
command = %s
timeout = 5
%s`, codexConfigHeader, tomlString(mcp), tomlString(profile), tomlString(root), extraArgs, tomlString(hookCommand), tomlString(hookCommand), codexConfigFooter)

	updated, err := updateCodexConfig(string(raw), block)
	if err != nil {
		return err
	}
	if updated != string(raw) {
		if err := writeCodexConfig(path, updated); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(out, path)
	return err
}

func updateCodexConfig(config, block string) (string, error) {
	before, current, managed := strings.Cut(config, codexConfigHeader)
	if managed {
		_, after, complete := strings.Cut(current, codexConfigFooter)
		if !complete || strings.Contains(after, codexConfigHeader) {
			return "", errors.New("invalid Knowledge context section in Codex config")
		}
		return before + block + after, nil
	}
	if strings.Contains(config, "mcp_servers.knowledge_context") {
		return "", errors.New("worktree already has a separate knowledge_context server")
	}
	if config == "" {
		return block, nil
	}
	return config + "\n\n" + block, nil
}

func writeCodexConfig(path, contents string) error {
	mode := os.FileMode(0600)
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("Codex config must be a regular file")
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "kn-codex-*.toml")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if _, err := file.WriteString(contents); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func tomlString(s string) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
