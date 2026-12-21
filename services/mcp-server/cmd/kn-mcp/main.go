// Command kn-mcp is the MCP server for the Knowledge API.
//
// stdio (default): launched by the AI tool; token from KN_TOKEN (scripts/kn-mcp-launch reads it
// from the Keychain). HTTP (--http ADDR): each client sends its own token in Authorization.
//
// Environment: KN_API_URL, KN_TOKEN, KN_AGENT, KN_PROJECT, KN_DEFAULT_SPACE.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"kn.local/contextengine"
	"kn.local/kclient"
	"kn.local/mcp/internal/tools"
)

const version = "0.1.0"

func main() {
	httpAddr := flag.String("http", "", "serve streamable HTTP on this address instead of stdio")
	session := flag.String("local-context-session", "", "operator-selected session for local stdio only")
	codexProfile := flag.String("codex-context-profile", "", "serve only Codex local context using this profile")
	workspace := flag.Bool("codex-workspace", false, "use the exact non-Git directory for Codex context")
	codexWorktree := flag.String("codex-worktree", "", "authorized Git worktree for the Codex context server")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *workspace || *codexProfile != "" || *codexWorktree != "" {
		if *httpAddr != "" || *session != "" || *codexProfile == "" || *codexWorktree == "" {
			log.Fatal("Codex context requires profile and worktree in standalone stdio mode")
		}
		if err := serveCodexContext(ctx, *codexProfile, *codexWorktree, *workspace); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}

	cfg := tools.Config{
		Agent:        envOr("KN_AGENT", "mcp-client"),
		Project:      os.Getenv("KN_PROJECT"),
		DefaultSpace: os.Getenv("KN_DEFAULT_SPACE"),
		Version:      version,
	}
	apiURL := envOr("KN_API_URL", kclient.DefaultURL)

	if *httpAddr != "" {
		if *session != "" {
			log.Fatal("local context requires stdio")
		}
		if err := serveHTTP(ctx, *httpAddr, apiURL, cfg); err != nil {
			log.Fatal(err)
		}
		return
	}

	token := os.Getenv("KN_TOKEN")
	if token == "" {
		log.Fatal("KN_TOKEN is not set (use scripts/kn-mcp-launch to read it from the Keychain)")
	}
	cfg.WorkDir, _ = os.Getwd()
	client := kclient.New(apiURL, token)
	client.UserAgent = "kn-mcp/" + version + " (" + cfg.Agent + ")"
	client.Lang = kclient.EnvLang()
	srv := newServer(cfg, client)
	if *session != "" {
		store, err := contextengine.Open(ctx, envOr("KN_PRINCIPAL", "me"), kclient.WorktreeRoot(cfg.WorkDir))
		if err != nil {
			log.Fatal(err)
		}
		if err := store.CheckSession(ctx, *session); err != nil {
			store.Close()
			log.Fatal(err)
		}
		defer store.Close()
		tools.RegisterLocalContext(srv, store, *session)
	}
	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func serveCodexContext(ctx context.Context, profile, worktree string, workspace bool) error {
	if kclient.ContextRoot("", workspace) != worktree {
		return fmt.Errorf("Codex context server must start in its configured directory")
	}
	store, err := contextengine.Open(ctx, profile, worktree)
	if err != nil {
		return err
	}
	defer store.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "knowledge_context", Version: version}, nil)
	tools.RegisterLocalContext(srv, store, "")
	return srv.Run(ctx, &mcp.StdioTransport{})
}

func newServer(cfg tools.Config, client *kclient.Client) *mcp.Server {
	st := tools.NewState(cfg, client)
	srv := mcp.NewServer(&mcp.Implementation{Name: "knowledge", Title: "Knowledge base (kn)", Version: version}, tools.Options(st))
	tools.Register(srv, st)
	return srv
}

// serveHTTP creates a server per session bound to the caller's own token. There is no working
// directory to detect a project from, so clients pass KN_PROJECT-like info via the X-KN-Project header.
func serveHTTP(ctx context.Context, addr, apiURL string, cfg tools.Config) error {
	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			return nil
		}
		c := cfg
		if p := r.Header.Get("X-KN-Project"); p != "" {
			c.Project = p
		}
		if a := r.Header.Get("X-KN-Agent"); a != "" {
			c.Agent = a
		}
		client := kclient.New(apiURL, token)
		client.UserAgent = "kn-mcp/" + version + " (" + c.Agent + ", http)"
		client.Lang = kclient.EnvLang()
		return newServer(c, client)
	}, nil)

	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Fprintf(os.Stderr, "kn-mcp listening on %s (streamable HTTP)\n", addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
