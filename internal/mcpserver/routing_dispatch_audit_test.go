// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/readiness"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

func profileFixtureRepo(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	brief := "brief.txt"
	if err := os.WriteFile(filepath.Join(root, brief), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", brief}, {"commit", "-m", "fixture"}} {
		cmd := exec.CommandContext(t.Context(), "/usr/bin/git", append([]string{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/var/empty", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture repository: %v: %s", err, out)
		}
	}
	return root, brief
}

func TestMCPAuditPreservesInitialChoiceAfterQueuedQuotaChange(t *testing.T) {
	checkQueuedProfile(t, "quality", false)
}

func checkQueuedProfile(t *testing.T, profile string, replay bool) {
	t.Helper()
	dir := t.TempDir()
	root, brief := profileFixtureRepo(t)
	codex, claude := filepath.Join(dir, "codex"), filepath.Join(dir, "claude")
	entered, release, trace := filepath.Join(dir, "started"), filepath.Join(dir, "release"), filepath.Join(dir, "arguments")
	if err := os.WriteFile(codex, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
cat > %q
if /usr/bin/grep -q "Reject fixture invocation" %q; then exit 1; fi
printf '%%s\n' "$@" > %q
if [ ! -e %q ]; then
  : > %q
  until [ -e %q ]; do sleep 0.02; done
fi
printf '%%s\n' '{"session_id":"fixture","result":"done","subtype":"success","usage":{"input_tokens":1,"output_tokens":1}}'
`, trace+".stdin", trace+".stdin", trace, entered, entered, release)
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := model.Config{
		StateDir:              filepath.Join(dir, "state"),
		CodexBarAccountSHA256: map[string]string{"codex": model.Hash([]byte("fixture-account"))},
		Repositories: map[string]model.Repo{"demo": {Root: root, DefaultRoutingProfile: "quality", AllowedPaths: []string{brief},
			Providers: []string{"codex", "claude"}, Limits: model.ProjectLimits{MaxActive: 1}}},
		Providers: []model.ProviderConfig{
			{ID: "codex", Path: codex, Model: "gpt-6.1-sol", AttestedAccount: "fixture-account"},
			{ID: "claude", Path: claude, Model: "claude-sonnet-5-5", AttestedAccount: "fixture-account"},
		},
	}
	reg := providers.New(cfg)
	reg.Candidates = slices.DeleteFunc(reg.Candidates, func(c model.Capability) bool {
		return c.Model != "gpt-6.1-sol" && c.Model != "claude-sonnet-5-5"
	})
	for i := range reg.Candidates {
		c := &reg.Candidates[i]
		if profile == "price" {
			c.Cost = &model.CostEvidence{Policy: "SUBSCRIPTION_ONLY", Status: "ZERO_COST_VERIFIED", Documented: "VERIFIED", RuntimeVerified: "VERIFIED", Account: "fixture-account", VerifiedRoute: &model.CostRoute{
				Provider: c.Provider, Model: c.Model, Fingerprint: c.Fingerprint, Adapter: "cli", Account: "fixture-account", Scope: model.AttemptScope{Mode: "read_only", DataClass: "synthetic"},
			}}
		}
		if reg.Candidates[i].Provider == "codex" {
			reg.Candidates[i].Quality = []model.QualityEvidence{{Role: "inference", Tier: 2, Source: "LIVE_DETERMINISTIC_ROLE_CALIBRATION"}}
		}
	}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	engine, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	session := connectRoutingServer(t, engine, cfg, reg)
	if profile == "price" {
		// Both workers have included receipts. The observed headroom breaks the tie.
		now, left := time.Now().UTC(), 89.0
		engine.SetQuotaForTest("codex", []providers.Quota{{Provider: "codex", Bucket: providers.BarCodexBurst, WindowMinutes: 300, Unit: "percent", State: "KNOWN", AccountMatch: "MATCHED", ObservedAt: now, Remaining: &left}})
	}
	call := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		out, err := callMCPTool(session, tool, args)
		if err != nil || out["code"] != nil {
			t.Fatalf("%s failed: %v, %v", tool, err, out)
		}
		return out
	}
	task := func(id string) map[string]any {
		return map[string]any{"repo_id": "demo", "request_id": id, "task": "Inspect brief.txt",
			"routing_profile": profile, "category": "coding", "deadline_seconds": 900,
			"allowed_paths": []string{brief}, "mode": "read_only", "data_class": "synthetic", "execution_mode": "async"}
	}
	holder := task("holder")
	holder["target"] = "claude"
	call("delegate_task", holder)
	ready, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(entered); err == nil {
			break
		}
		select {
		case <-ticker.C:
		case <-ready.Done():
			t.Fatal("mock CLI did not acquire the repository slot")
		}
	}

	req := task("queued")
	criteria := []model.Check{{ID: "brief", Description: "Check the scoped brief contents"}}
	req["acceptance"] = criteria
	source := "request"
	if replay && profile == "quality" {
		delete(req, "routing_profile")
		source = "repo_config"
	}
	req["target"] = map[string]any{"provider": "auto", "effort": "max"}
	submitted := call("delegate_task", req)
	id, ok := submitted["job_id"].(string)
	before, routed := submitted["route_decision"].(map[string]any)
	if !ok || !routed || before["selected_model"] != "codex/gpt-6.1-sol" || before["resolved_effort"] != "xhigh" {
		t.Fatalf("initial selection did not choose Codex xhigh: %v", submitted)
	}
	if profile != "price" && (before["capacity_state"] != "UNKNOWN" || before["quota_pressure"] != nil) {
		t.Fatalf("unobserved worker has numeric quota pressure: %v", before)
	}
	now := time.Now().UTC()
	reset, remaining := now.Add(5*time.Hour), 0.0
	engine.SetQuotaForTest("codex", []providers.Quota{{
		Provider: "codex", Bucket: providers.BarCodexBurst, State: "EXHAUSTED", AccountMatch: "MATCHED",
		Unit: "percent", Remaining: &remaining, WindowMinutes: 300, ObservedAt: now, ResetAt: &reset, Confidence: "exact",
	}})
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	done, err := engine.Wait(t.Context(), id, 15*time.Second)
	if err != nil || done.Status != model.Completed || len(done.Attempts) != 1 || done.Attempts[0].Provider != "claude" {
		t.Fatalf("queued selection not rerouted to Claude: status %s, attempts %+v, err %v", done.Status, done.Attempts, err)
	}
	args, err := os.ReadFile(trace)
	if err != nil || !strings.Contains(string(args), "--effort\nmax\n") {
		t.Fatalf("mock Claude argv does not include max effort: %q, %v", args, err)
	}
	audit := call("get_routing_audit", map[string]any{"job_id": id})
	first, _ := audit["first_decision"].(map[string]any)
	if first["selected_model"] != before["selected_model"] || first["resolved_effort"] != "xhigh" ||
		first["reason"] != "PROFILE_"+strings.ToUpper(profile) || first["capacity_state"] != before["capacity_state"] || first["quota_pressure"] != before["quota_pressure"] {
		t.Errorf("first decision lost its selected model, effort, reason, or unknown capacity: %v", first)
	}
	actual, _ := audit["execution_attempts"].([]any)
	if len(actual) != 1 {
		t.Fatalf("expected one actual attempt: %v", audit)
	}
	attempt, _ := actual[0].(map[string]any)
	if attempt["provider"] != "claude" || attempt["model"] != "claude-sonnet-5-5" ||
		attempt["target_effort"] != "max" || attempt["status"] != "SUCCESS" {
		t.Fatalf("unexpected execution audit: %v", attempt)
	}
	if !replay {
		return
	}
	// Capture the fallback worker's effective input independently from its CLI argv.
	var input struct {
		model.Task
		Files map[string]string `json:"files"`
	}
	body, err := os.ReadFile(trace + ".stdin")
	if err != nil || json.Unmarshal(body, &input) != nil || done.Attempts[0].EffectiveScope == nil {
		t.Fatal("worker input capture missing")
	}
	scope := done.Attempts[0].EffectiveScope
	input.Mode, input.DataClass = scope.Mode, scope.DataClass
	observed := model.DigestWorkerInput(input.Task, input.Files, nil, nil)
	wantTask := model.Task{Objective: "Inspect brief.txt", Mode: "read_only", DataClass: "synthetic", AllowedPaths: []string{brief}, Acceptance: criteria}
	if observed != model.DigestWorkerInput(wantTask, map[string]string{brief: "fixture"}, nil, nil) {
		t.Fatal("actual worker task differs from authorized benchmark input")
	}
	if profile == "quality" {
		// Both outcomes traverse delegate_task, the real CLI serializer/process
		// launcher and the durable scheduler record before reaching the validator.
		failedReq := task("failed-input")
		failedReq["target"] = "claude"
		failedReq["task"] = "Reject fixture invocation"
		failedReq["acceptance"] = criteria
		failedID := call("delegate_task", failedReq)["job_id"].(string)
		failed, err := engine.Wait(t.Context(), failedID, 15*time.Second)
		if err != nil || len(failed.Attempts) != 1 || failed.Attempts[0].Code == "" {
			t.Fatalf("failed invocation missing: %v", err)
		}
		_, records, err := store.ReadEvidence(t.Context(), cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, job := range []model.Job{done, failed} {
			idx := slices.IndexFunc(records, func(j store.JobEvidence) bool { return j.ID == job.ID })
			if idx < 0 {
				t.Fatal("missing stored job")
			}
			a := job.Attempts[0]
			expected := observed
			if job.ID == failedID {
				expected.ObjectiveSHA256 = model.Hash([]byte("Reject fixture invocation"))
			}
			claim := readiness.BenchmarkAttempt{JobID: job.ID, WorkerAttempt: 1, RequestID: job.RequestID, Provider: a.Provider, Model: a.Model, Effort: a.ResolvedEffort, ObservedInput: &expected}
			if job.ID != failedID {
				exit := 0
				claim.ProcessExitCode = &exit
				claim.ProviderReply = readiness.BenchmarkProviderReply{Status: "OK", ReportedSuccess: true}
				claim.Verification.IndependentVerified = true
			}
			if err := readiness.VerifyBenchmarkAttemptInput(records[idx], claim); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(a.ObservedInput)
			if err != nil || strings.Contains(string(body), brief) || strings.Contains(string(body), "fixture") {
				t.Fatal("worker evidence exposed input")
			}
		}
	}
	if audit["routing_profile"] != profile || audit["routing_profile_source"] != source {
		t.Fatalf("wrong effective routing profile/source: %v", audit)
	}
	fresh := task("after-quota-change")
	freshResult := call("delegate_task", fresh)
	freshID, _ := freshResult["job_id"].(string)
	freshRoute, _ := freshResult["route_decision"].(map[string]any)
	if freshID == id || freshRoute["selected_model"] != "claude/claude-sonnet-5-5" {
		t.Fatal(freshResult)
	}
	if freshJob, err := engine.Wait(t.Context(), freshID, 15*time.Second); err != nil || freshJob.Status != model.Completed {
		t.Fatalf("fresh job: %s, %v", freshJob.Status, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	session = connectRoutingServer(t, next, cfg, reg)
	retry := call("delegate_task", req)
	replayedAudit := call("get_routing_audit", map[string]any{"job_id": id})
	if retry["job_id"] != id || !reflect.DeepEqual(retry["route_decision"], before) || !reflect.DeepEqual(replayedAudit["execution_attempts"], actual) || !reflect.DeepEqual(replayedAudit["first_decision"], first) {
		t.Fatalf("replay changed job, route or attempts: %v %v", retry, replayedAudit)
	}
}
