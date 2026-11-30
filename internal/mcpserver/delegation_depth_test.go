// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import "testing"

func TestDelegationReplayRequiresSameSessionDepth(t *testing.T) {
	session, engine, _, _ := setupTestServer(t)
	ctx := t.Context()
	t.Setenv("AHENK_MAX_DEPTH", "3")
	t.Setenv("AHENK_CHILD_SESSION", "1")
	for _, tool := range []string{"delegate_task", "delegate_batch"} {
		t.Run(tool, func(t *testing.T) {
			t.Setenv("AHENK_CHILD_DEPTH", "1")
			item := map[string]any{"worker_depth": 1, "objective": "inspect fixture", "max_depth": 8, "mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"fixture.txt"}, "acceptance": []map[string]any{{"id": "ok", "description": "inspect fixture"}}}
			args := map[string]any{"request_id": tool, "repo_id": "test-repo"}
			if tool == "delegate_task" {
				args["task"], args["execution_mode"] = item, "async"
			} else {
				item["key"] = "inspect"
				args["items"] = []any{item}
			}
			call := func() map[string]any { return callServerTool(ctx, t, session, tool, args) }
			first := call()
			if first["job_id"] == nil {
				t.Fatalf("initial admission: %v", first)
			}
			job, err := engine.Get(first["job_id"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if tool == "delegate_batch" {
				if len(job.Children) != 1 {
					t.Fatalf("expected one batch child")
				}
				job, err = engine.Get(job.Children[0])
				if err != nil {
					t.Fatal(err)
				}
			}
			if job.Task.WorkerDepth != 2 || job.Task.MaxDepth != 3 {
				t.Fatalf("admitted worker depth/limit = %d/%d", job.Task.WorkerDepth, job.Task.MaxDepth)
			}
			if replay := call(); replay["job_id"] != first["job_id"] {
				t.Fatalf("same-session replay: %v", replay)
			}
			t.Setenv("AHENK_CHILD_DEPTH", "2")
			if replay := call(); replay["code"] != "IDEMPOTENCY_CONFLICT" {
				t.Fatalf("expected conflict for changed session depth: %v", replay)
			}
		})
	}
}
