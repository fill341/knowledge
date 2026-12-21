package kclient

import (
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitRemote returns the URL of the "origin" remote of the repository in dir, or "".
func GitRemote(dir string) string {
	return git(dir, "remote", "get-url", "origin")
}

// RepoIDs identifies the git repository containing dir, best first: the origin remote (stable across machines),
// then file://<repository root> for repositories without a remote. Empty outside a git repository, so a plain
// folder (for example $HOME, where some clients start MCP servers) never matches a project.
func RepoIDs(dir string) []string {
	root := WorktreeRoot(dir)
	if root == "" {
		return nil
	}
	var ids []string
	if r := GitRemote(dir); r != "" {
		ids = append(ids, r)
	}
	return append(ids, (&url.URL{Scheme: "file", Path: root}).String())
}

// WorktreeRoot returns the canonical Git worktree root, or an empty string outside a worktree.
func WorktreeRoot(dir string) string {
	root := git(dir, "rev-parse", "--show-toplevel")
	if root != "" {
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			return resolved
		}
	}
	return root
}

func git(dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ContextRoot keeps Git discovery as the default. Explicit workspace mode
// identifies only the exact directory, never its parents or nested repositories.
func ContextRoot(dir string, workspace bool) string {
	if !workspace {
		return WorktreeRoot(dir)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil || WorktreeRoot(root) != "" {
		return ""
	}
	return root
}
