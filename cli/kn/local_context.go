package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"kn.local/contextengine"
	"kn.local/kclient"
)

func localContext(ctx context.Context, profile string, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("use local-context start, index, recall, read, resume, stats or purge")
	}
	action := args[0]
	switch action {
	case "codex-setup":
		return codexSetup(profile, args[1:], out)
	case "codex-hook":
		return codexHook(ctx, profile, args[1:], in, out)
	}
	flags := flag.NewFlagSet("local-context "+action, flag.ContinueOnError)
	workspace := flags.Bool("workspace", false, "use the exact non-Git directory")
	session := flags.String("session", os.Getenv("KN_CONTEXT_SESSION"), "local session ID")
	var label, eventKey string
	var tokens, offset int
	switch action {
	case "start", "stats", "purge":
	case "index":
		flags.StringVar(&label, "label", "", "source label")
		flags.StringVar(&eventKey, "event-key", "", "idempotency key for capture")
	case "recall", "read", "resume":
		flags.IntVar(&tokens, "max-tokens", 0, "upper bound on estimated response tokens")
		if action == "read" {
			flags.IntVar(&offset, "offset", 0, "starting byte offset")
		}
	default:
		return fmt.Errorf("unknown local-context action %q", action)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if action != "start" && *session == "" {
		return errors.New("use --session or set KN_CONTEXT_SESSION to a local session ID")
	}
	if action == "read" && flags.NArg() != 1 {
		return errors.New("local-context read requires one source ID")
	}
	if action == "recall" && flags.NArg() == 0 {
		return errors.New("local-context recall requires a query")
	}
	if action != "read" && action != "recall" && flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments for local-context %s", action)
	}

	var body []byte
	if action == "index" {
		var err error
		body, err = io.ReadAll(io.LimitReader(in, contextengine.MaxInputBytes+1))
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	root := kclient.ContextRoot("", *workspace)
	if *workspace && root == "" {
		return errors.New("--workspace requires a directory outside Git")
	}
	store, err := contextengine.Open(ctx, profile, root)
	if err != nil {
		return err
	}
	defer store.Close()

	encoder := json.NewEncoder(out)
	var result any
	switch action {
	case "start":
		var id string
		id, err = store.Start(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id)
		return err
	case "index":
		result, err = store.Index(ctx, *session, label, string(body), eventKey)
	case "recall":
		result, err = store.Recall(ctx, *session, strings.Join(flags.Args(), " "), tokens)
	case "read":
		result, err = store.Read(ctx, *session, flags.Arg(0), offset, tokens)
	case "resume":
		result, err = store.Resume(ctx, *session, tokens)
	case "stats":
		result, err = store.Stats(ctx, *session)
	case "purge":
		return store.Purge(ctx, *session)
	}
	if err != nil {
		return err
	}
	return encoder.Encode(result)
}
