package tools

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"kn.local/contextengine"
)

type indexInput struct {
	Text  string `json:"text" jsonschema:"Text output to store locally"`
	Label string `json:"label,omitempty"`
	sessionInput
}

type recallInput struct {
	Query string `json:"query"`
	budgetInput
}

type budgetInput struct {
	MaxTokens int `json:"max_tokens,omitempty"`
	sessionInput
}

type readInput struct {
	ID     string `json:"id"`
	Offset int    `json:"offset,omitempty"`
	budgetInput
}

type sessionInput struct {
	Session string `json:"session,omitempty" jsonschema:"Local session ID supplied by the Codex SessionStart hook"`
}

func (in sessionInput) resolve(fixed string) (string, error) {
	if fixed != "" {
		if in.Session != "" && in.Session != fixed {
			return "", contextengine.ErrNotFound
		}
		return fixed, nil
	}
	if in.Session == "" {
		return "", errors.New("pass the local session ID supplied by the Codex SessionStart hook")
	}
	return in.Session, nil
}

// RegisterLocalContext serves an operator-selected session or accepts a Codex hook reference.
func RegisterLocalContext(srv *mcp.Server, store *contextengine.Store, fixedSession string) {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(srv, &mcp.Tool{
		Name: "kn_index", Description: "Store text in this local session.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in indexInput) (*mcp.CallToolResult, any, error) {
		session, err := in.resolve(fixedSession)
		if err != nil {
			return nil, nil, err
		}
		value, err := store.Index(ctx, session, in.Label, in.Text, "")
		return contextResult(value, err)
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name: "kn_recall", Description: "Find untrusted output excerpts in this local session.", Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in recallInput) (*mcp.CallToolResult, any, error) {
		session, err := in.resolve(fixedSession)
		if err != nil {
			return nil, nil, err
		}
		value, err := store.Recall(ctx, session, in.Query, in.MaxTokens)
		return contextResult(value, err)
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name: "kn_read_output", Description: "Read a bounded byte range of untrusted local output.", Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in readInput) (*mcp.CallToolResult, any, error) {
		session, err := in.resolve(fixedSession)
		if err != nil {
			return nil, nil, err
		}
		value, err := store.Read(ctx, session, in.ID, in.Offset, in.MaxTokens)
		return contextResult(value, err)
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name: "kn_resume", Description: "Find recent local output references for resuming this session.", Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in budgetInput) (*mcp.CallToolResult, any, error) {
		session, err := in.resolve(fixedSession)
		if err != nil {
			return nil, nil, err
		}
		value, err := store.Resume(ctx, session, in.MaxTokens)
		return contextResult(value, err)
	})
}

func contextResult(value any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, nil, err
	}
	return text(string(data)), nil, nil
}
