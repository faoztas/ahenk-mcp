// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Read the first block as a text-only client would, then compare both wire views.
func textObject(t *testing.T, r *mcp.CallToolResult) map[string]any {
	t.Helper()
	if len(r.Content) != 1 {
		t.Fatalf("got %d content blocks, want one", len(r.Content))
	}
	block, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text, got %T", r.Content[0])
	}
	var got, structured map[string]any
	if err := json.Unmarshal([]byte(block.Text), &got); err != nil {
		t.Fatalf("invalid first-block JSON: %v", err)
	}
	b, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &structured); err != nil || got == nil || !reflect.DeepEqual(got, structured) {
		t.Fatal("text object differs from structured content")
	}
	return got
}

type failingTextValue struct{}

func (failingTextValue) MarshalJSON() ([]byte, error) {
	return nil, errors.New("private-fixture@example.invalid")
}

func requireInternalResult(t *testing.T, r *mcp.CallToolResult) {
	t.Helper()
	want := map[string]any{"schema_version": float64(1), "code": "INTERNAL", "message": "Ahenk could not complete the operation", "retryable": false}
	if !r.IsError || !reflect.DeepEqual(textObject(t, r), want) {
		t.Fatal("expected only the generic INTERNAL tool error")
	}
}

func TestTextContentMarshalFailure(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for name, value := range map[string]any{"unsupported": make(chan int), "marshaler": failingTextValue{}} {
		add(server, nil, name, "fixture", toolDiagnostic, func(context.Context, listInput) (response, error) {
			return response{"job_id": "private-fixture", "value": value}, nil
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ct, st := mcp.NewInMemoryTransports()
	go server.Run(ctx, st)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, name := range []string{"unsupported", "marshaler"} {
		t.Run(name, func(t *testing.T) {
			callCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: name})
			if err != nil {
				t.Fatalf("expected tool error over MCP, got %v", err)
			}
			requireInternalResult(t, r)
		})
	}
	t.Run("error_metadata", func(t *testing.T) {
		requireInternalResult(t, toolError(model.Error("INVALID_INPUT", "bad input"), response{
			"route_decision": map[string]any{"quota_pressure": math.NaN()},
		}))
	})
}

func TestTextContentGenericError(t *testing.T) {
	requireInternalResult(t, toolError(errors.New("private-fixture@example.invalid")))
}

func TestTextContentDelegateTask(t *testing.T) {
	session, _ := setupTestMCPServer(t)
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "delegate_task", Arguments: map[string]any{
		"task": "Implement interval search", "repo_id": "test-repo", "execution_mode": "async",
	}})
	if err != nil || r.IsError {
		t.Fatalf("delegate_task failed: %v", err)
	}
	out := textObject(t, r)
	if id, ok := out["job_id"].(string); !ok || id == "" {
		t.Fatal("missing delegated job ID")
	}
}

func TestTextContentInvalidJobID(t *testing.T) {
	session, _ := setupTestMCPServer(t)
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "wait_jobs", Arguments: map[string]any{"job_ids": []string{"private-fixture@example.invalid"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := textObject(t, r)
	if !r.IsError || out["code"] != "INVALID_INPUT" || out["message"] != "invalid job ID" {
		t.Fatal("expected an invalid job ID error without the rejected value")
	}
}
