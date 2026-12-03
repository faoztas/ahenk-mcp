// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestStaleHostReconnectPreservesJob(t *testing.T) {
	f := newClientPreferenceFixture(t)
	lock, err := store.Open(f.state)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("older owner without IPC", func(t *testing.T) {
		legacy := f.connect(t, "locked")
		caps := f.call(t, legacy, "list_capabilities", map[string]any{})
		if caps["scheduler_status"] != "state_busy" {
			t.Fatal("expected busy lock-only state")
		}
		assertToolDenied(t, f, legacy, "delegate_task", preferenceSubmission("unsubmitted", "Inspect fixture.txt"), "STATE_BUSY")
	})
	lock.Close()
	owner := f.connect(t, "owner")
	req := preferenceSubmission("original", "Inspect fixture.txt")
	id := preferenceField[string](t, f.call(t, owner, "delegate_task", req), "job_id")
	peer := f.connect(t, "peer")
	f.wait(t, peer, id)
	newer := f
	newer.binary = filepath.Join(filepath.Dir(f.binary), "newer")
	if b, err := exec.CommandContext(f.ctx, "go", "build", "-mod=readonly", "-ldflags=-buildid=h1-test", "-o", newer.binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, b)
	}
	changed := f
	cfg, err := model.LoadConfig(f.config)
	if err != nil {
		t.Fatal(err)
	}
	delete(cfg.Repositories, "demo")
	changed.config = filepath.Join(filepath.Dir(f.config), "other.json")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(changed.config, b, 0600); err != nil {
		t.Fatal(err)
	}
	slow := preferenceSubmission("running", "fixture:slow")
	slowID := preferenceField[string](t, f.call(t, owner, "delegate_task", slow), "job_id")
	args := map[string]any{"job_id": slowID}
	for {
		st := f.call(t, peer, "get_job_status", args)
		if st["status"] == model.Running && st["attempt_count"] == float64(1) {
			break
		}
		if model.Terminal(preferenceField[string](t, st, "status")) {
			t.Fatal("slow job terminated before owner test")
		}
		select {
		case <-f.ctx.Done():
			t.Fatal("no running attempt")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, tc := range []struct {
		name    string
		fixture clientPreferenceFixture
	}{{"new build", newer}, {"other config", changed}} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.fixture.connect(t, "incompatible")
			caps := tc.fixture.call(t, s, "list_capabilities", map[string]any{})
			bin, err := os.ReadFile(tc.fixture.binary)
			if err != nil {
				t.Fatal(err)
			}
			if caps["scheduler_status"] != "state_busy" || caps["binary_sha256"] != model.Hash(bin) || caps["next_action"] != "reconnect_after_owner_exits" {
				t.Fatalf("incompatible owner reports %v", caps["scheduler_status"])
			}
			assertToolDenied(t, f, s, "delegate_task", preferenceSubmission("unsubmitted", "Inspect fixture.txt"), "STATE_BUSY")
			assertToolDenied(t, f, s, "get_job_status", map[string]any{"job_id": id}, "STATE_BUSY")
		})
	}
	if replay := f.call(t, peer, "delegate_task", slow); replay["job_id"] != slowID || replay["status"] != model.Running || replay["attempt_count"] != float64(1) {
		t.Fatal("incompatible connection disturbed the active attempt")
	}
	f.call(t, owner, "cancel_job", args)
	f.call(t, owner, "wait_jobs", model.WaitJobsInput{JobIDs: []string{slowID}, TimeoutSeconds: 10})
	f.close(t, peer, owner)
	active := newer.connect(t, "reconnected")
	caps := newer.call(t, active, "list_capabilities", map[string]any{})
	bin, err := os.ReadFile(newer.binary)
	if err != nil {
		t.Fatal(err)
	}
	if caps["binary_sha256"] != model.Hash(bin) || caps["scheduler_status"] != "active" {
		t.Fatal("new owner identity")
	}
	replay := newer.call(t, active, "delegate_task", req)
	if replay["job_id"] != id || replay["attempt_count"] != float64(1) {
		t.Fatal("replay lost attempt")
	}
	_, jobs, err := store.ReadEvidence(f.ctx, f.state)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("durable jobs %d: %v", len(jobs), err)
	}
}

func assertToolDenied(t *testing.T, f clientPreferenceFixture, s *mcp.ClientSession, name string, args any, code string) {
	t.Helper()
	result, err := s.CallTool(f.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := result.StructuredContent.(map[string]any)
	if !result.IsError || out["code"] != code || out["job_id"] != nil || (code == "POLICY_DENIED" && out["gate"] != "RECURSIVE_DELEGATION_DENIED") {
		t.Errorf("%s: want %s, got code %v", name, code, out["code"])
	}
}

func TestWorkerSessionDelegationPolicy(t *testing.T) {
	f := newClientPreferenceFixture(t)
	childEnv := []string{"AHENK_CHILD_SESSION=1", "AHENK_CHILD_DEPTH=1", "AHENK_MAX_DEPTH=1"}
	for _, proxy := range []bool{false, true} {
		var owner *mcp.ClientSession
		if proxy {
			owner = f.connect(t, "owner")
		}
		child := f.connect(t, "worker", childEnv...)
		batch := model.Batch{RepoID: "demo", RequestID: "worker-batch", Items: []model.Item{{Key: "work", Task: model.Task{Objective: "Inspect fixture.txt", Mode: "read_only", DataClass: "synthetic", AllowedPaths: []string{"fixture.txt"}, Acceptance: []model.Check{{ID: "inspect", Description: "Inspect fixture"}}}}}}
		for _, name := range []string{"delegate_task", "spawn_subagent", "delegate_batch"} {
			var args any = preferenceSubmission("worker-"+name, "Inspect fixture.txt")
			if name == "delegate_batch" {
				args = batch
			}
			assertToolDenied(t, f, child, name, args, "POLICY_DENIED")
		}
		if !proxy {
			top := f.connect(t, "unrestricted-peer")
			req := preferenceSubmission("top-level", "Inspect fixture.txt")
			id := preferenceField[string](t, f.call(t, top, "delegate_task", req), "job_id")
			f.wait(t, top, id)
			f.close(t, top)
		} else {
			malformed := f.connect(t, "invalid-depth", "AHENK_CHILD_SESSION=1", "AHENK_CHILD_DEPTH=invalid", "AHENK_MAX_DEPTH=5")
			req := preferenceSubmission("invalid-depth", "Inspect fixture.txt")
			req["max_depth"] = 5
			assertToolDenied(t, f, malformed, "spawn_subagent", req, "POLICY_DENIED")
			f.close(t, malformed)
		}
		f.close(t, child)
		if owner != nil {
			allowed := f.connect(t, "nested", "AHENK_CHILD_SESSION=1", "AHENK_CHILD_DEPTH=1", "AHENK_MAX_DEPTH=2")
			req := preferenceSubmission("nested", "Inspect fixture.txt")
			req["max_depth"] = 5
			id := preferenceField[string](t, f.call(t, allowed, "delegate_task", req), "job_id")
			f.wait(t, owner, id)
			_, jobs, err := store.ReadEvidence(f.ctx, f.state)
			if err != nil || len(jobs) != 2 || jobs[0].ID != id || jobs[0].Task.WorkerDepth != 2 || jobs[0].Task.MaxDepth != 2 {
				t.Errorf("unexpected nested depth or extra submissions")
			}
			f.close(t, allowed, owner)
		}
	}
}

func TestOperatorJobDiagnosticsScoped(t *testing.T) {
	f := newClientPreferenceFixture(t)
	cfg, err := model.LoadConfig(f.config)
	if err != nil {
		t.Fatal(err)
	}
	// Both projects are registered in this configuration. A scoped lookup
	// must still respect the caller's requested project.
	cfg.Repositories["second"] = cfg.Repositories["demo"]
	configBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.config, configBytes, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.state)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct{ id, repo, reason string }{{"invalid-config", "demo", "cli_invalid_config"}, {"invalid-args", "demo", "cli_invalid_arguments"}, {"opaque", "demo", "private-marker"}, {"second-job", "second", "cli_invalid_config"}, {"hidden-job", "other", "cli_invalid_config"}} {
		j := model.Job{ID: tc.id, RequestID: tc.id, RepoID: tc.repo, PolicyDigest: cfg.Repositories["demo"].PolicyDigest(), Status: model.Failed, Reason: "EXECUTION_FAILED", CreatedAt: now, Task: model.Task{Objective: "private-marker"}, Attempts: []model.Attempt{{Number: 1, Provider: "codex", Code: "EXECUTION_FAILED", ProviderReason: tc.reason, StartedAt: now, FinishedAt: &now}}}
		if _, err := db.Insert([]model.Job{j}, tc.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range []model.Job{
		{ID: "no-worker", Status: model.Blocked, Reason: "PRICE_EVIDENCE_REQUIRED"},
		{ID: "fallback", Status: model.Completed, InitialRoute: &model.InitialRoute{Provider: "codex", Model: "fixture", CapacityState: "STALE"}, Attempts: []model.Attempt{{Number: 1, Provider: "codex", Code: "EXECUTION_FAILED", ProviderReason: "cli_invalid_config", FinishedAt: &now}, {Number: 2, Provider: "fixture-b", FinishedAt: &now}}, Result: &model.Result{Checks: []model.CheckEvidence{{Status: "PASSED"}}, Verification: []string{"SCOPED_CONTEXT", "private-marker"}}},
		{ID: "old-policy", Status: model.Failed, PolicyDigest: "retired"},
	} {
		j.RepoID = "demo"
		j.RequestID = j.ID
		j.CreatedAt = now
		if j.PolicyDigest == "" {
			j.PolicyDigest = cfg.Repositories["demo"].PolicyDigest()
		}
		if _, err := db.Insert([]model.Job{j}, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 40; i++ {
		if err := db.RecordRoutingAudit(store.JobRoutingAudit{JobID: "invalid-args", AttemptNumber: i, DispatchStatus: "FAILED", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s := f.connect(t, "operator")
	for _, tool := range []string{"get_job_status", "get_routing_audit"} {
		for id, reason := range map[string]string{"invalid-config": "cli_invalid_config", "invalid-args": "cli_invalid_arguments", "opaque": ""} {
			out := f.call(t, s, tool, map[string]any{"job_id": id})
			raw, _ := json.Marshal(out)
			if strings.Contains(string(raw), "private-marker") {
				t.Fatal("unexpected private field")
			}
			a := out["execution_attempts"].([]any)[0].(map[string]any)
			if (reason != "" && (a["provider_reason"] != reason || out["next_action"] == nil)) || a["reason_code"] != "EXECUTION_FAILED" {
				t.Errorf("%s %s missing reason or action", tool, id)
			}
		}
		if tool == "get_routing_audit" {
			audit := f.call(t, s, tool, map[string]any{"job_id": "invalid-args"})
			history := preferenceField[[]any](t, audit, "attempts")
			if len(history) != 32 || audit["attempts_truncated"] != true || history[0].(map[string]any)["attempt_number"] != float64(9) {
				t.Error("legacy audit history is unbounded")
			}
		}
		noWorker := f.call(t, s, tool, map[string]any{"job_id": "no-worker"})
		if noWorker["execution_state"] != "no_attempt" || noWorker["reason_code"] != "PRICE_EVIDENCE_REQUIRED" {
			t.Error("missing pre-dispatch evidence")
		}
		fallback := f.call(t, s, tool, map[string]any{"job_id": "fallback"})
		markers, ok := fallback["verification"].([]any)
		if !ok || len(markers) != 1 || markers[0] != "SCOPED_CONTEXT" {
			t.Error("missing safe verification outcome")
		}
		if fallback["check_summary"] != "PASSED" || fallback["next_action"] != nil || fallback["first_decision"].(map[string]any)["capacity_state"] != "STALE" {
			t.Error("incorrect fallback diagnostics")
		}
		assertToolDenied(t, f, s, tool, map[string]any{"job_id": "second-job", "repo_id": "demo"}, "NOT_FOUND")
		scoped := f.call(t, s, tool, map[string]any{"job_id": "second-job", "repo_id": "second"})
		if scoped["job_id"] != "second-job" {
			t.Error("authorized project lost job")
		}
		assertToolDenied(t, f, s, tool, map[string]any{"job_id": "hidden-job"}, "NOT_FOUND")
	}
	p := routingWebFixture{cfg: cfg, handler: newRoutingWebPanel(routingWebFixtureHost, cfg, "demo", routingWebFixtureBootstrap, time.Minute)}
	token := p.bootstrap(t)
	if r := p.request("GET", "/jobs", routingWebFixtureHost, "", "", ""); r.Code != 401 {
		t.Errorf("anonymous jobs status %d", r.Code)
	}
	r := p.request("GET", "/jobs", routingWebFixtureHost, "", token, "")
	body := r.Body.String()
	if r.Code != 200 || !strings.Contains(body, "cli_invalid_config") || strings.Contains(body, "private-marker") || strings.Contains(body, "hidden-job") || strings.Contains(body, "old-policy") || strings.Contains(body, "second-job") {
		t.Errorf("panel projection HTTP %d", r.Code)
	}
}

func TestIPCScopeRejectsUnserializableConfiguration(t *testing.T) {
	cfg := model.Config{CapacityPolicy: model.CapacityPolicy{CodexLow: math.NaN()}}
	if scope, err := ipcScope(cfg, model.Hash([]byte("test"))); err == nil || scope != "" {
		t.Fatal("unserializable scope was accepted")
	}
}
