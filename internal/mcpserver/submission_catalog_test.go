// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSubmissionCatalogContext(t *testing.T) {
	for _, path := range []string{"auto", "explicit", "batch"} {
		for _, interrupt := range []string{"cancel", "deadline"} {
			t.Run(path+"/"+interrupt, func(t *testing.T) {
				repo := model.Repo{Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"opencode"}}
				if interrupt == "deadline" {
					repo.Limits.MaxDeadlineSeconds = 1
				}
				cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{"demo": repo}}
				db, err := store.Open(cfg.StateDir)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				started, stopped := make(chan struct{}, 1), make(chan error, 1)
				release := make(chan struct{})
				reg := providers.Registry{RefreshOpenCode: func(ctx context.Context) ([]model.Capability, error) {
					select {
					case started <- struct{}{}:
					default:
					}
					select {
					case <-ctx.Done():
					case <-release:
					}
					select {
					case stopped <- ctx.Err():
					default:
					}
					return nil, ctx.Err()
				}}
				e, err := orchestration.New(cfg, db, reg)
				if err != nil {
					t.Fatal(err)
				}
				defer e.Close()
				defer close(release)
				session := connectRoutingServer(t, e, cfg, reg)
				tool := "delegate_task"
				args := map[string]any{"repo_id": "demo", "request_id": "observe", "objective": "inspect fixture", "execution_mode": "async"}
				if path == "explicit" {
					args["preferred_provider"] = "opencode"
				}
				if path == "batch" {
					tool = "delegate_batch"
					args = map[string]any{"repo_id": "demo", "request_id": "observe", "items": []any{map[string]any{"key": "inspect", "objective": "inspect fixture", "mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"."}, "acceptance": []model.Check{{ID: "inspect", Description: "inspect fixture"}}}}}
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				}()
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					t.Fatal("catalog wait never started")
				}
				want := context.DeadlineExceeded
				if interrupt == "cancel" {
					cancel()
					want = context.Canceled
				}
				select {
				case got := <-stopped:
					if got != want {
						t.Fatalf("observer error = %v, want %v", got, want)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("catalog observer outlived admission context")
				}
				<-done
				// Deadline tests receive the server's response before inspecting durable state.
				if interrupt == "deadline" {
					_, jobs, err := store.ReadEvidence(t.Context(), cfg.StateDir)
					if err != nil || len(jobs) != 0 {
						t.Fatalf("expired admission persisted %d jobs: %v", len(jobs), err)
					}
				}
			})
		}
	}
}
