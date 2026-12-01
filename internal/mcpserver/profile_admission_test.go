// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

func TestCLIBillingAdmission(t *testing.T) {
	const admissionTimeout = 30 * time.Second
	root, brief := profileFixtureRepo(t)
	for _, tc := range []struct{ name, provider, profile, policy, account, reason string }{
		{"metered_codex", "codex", "quality", "METERED_API", "", "ZERO_COST_UNVERIFIED"},
		{"fixture_label_on_metered_cli", "codex", "quality", "METERED_API", "", "ZERO_COST_UNVERIFIED"},
		{"receipt_from_other_worker", "claude", "quality", "SUBSCRIPTION_ONLY", "fixture", "ZERO_COST_UNVERIFIED"},
		{"paid_claude", "claude", "price_performance", "PAID", "", "ZERO_COST_UNVERIFIED"},
		{"foreign_account", "codex", "quality", "SUBSCRIPTION_ONLY", "foreign", "ZERO_COST_UNVERIFIED"},
		{"unpriced_cli", "claude", "price", "", "", "PRICE_EVIDENCE_REQUIRED"},
		{"subscription_without_receipt", "claude", "price", "SUBSCRIPTION_ONLY", "fixture", "PRICE_EVIDENCE_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin, marker := filepath.Join(dir, tc.provider), filepath.Join(dir, "spawned")
			if err := os.WriteFile(bin, []byte(fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 1\n", marker)), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := model.Config{StateDir: filepath.Join(dir, "state"), Repositories: map[string]model.Repo{"demo": {Root: root, AllowedPaths: []string{brief}, Providers: []string{tc.provider}}}, Providers: []model.ProviderConfig{{ID: tc.provider, Path: bin, AttestedAccount: "fixture"}}}
			reg := providers.New(cfg)
			var caps []model.Capability
			for _, c := range reg.Candidates {
				if c.Provider == tc.provider && c.Status == "available" {
					if tc.policy != "" {
						c.Cost = &model.CostEvidence{Policy: tc.policy, Account: tc.account}
					}
					switch tc.name {
					case "fixture_label_on_metered_cli":
						c.Mode = "fixture"
					case "receipt_from_other_worker":
						c.Cost.VerifiedRoute = &model.CostRoute{Provider: "codex", Model: "gpt-6.1-sol", Fingerprint: model.Hash([]byte("other worker")), Adapter: "cli", Account: "fixture"}
					}
					caps = append(caps, c)
					break
				}
			}
			if len(caps) != 1 {
				t.Fatal("missing fake CLI candidate")
			}
			reg.Candidates = caps
			db, err := store.Open(cfg.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			e, err := orchestration.New(cfg, db, reg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := e.Close(); err != nil {
					t.Errorf("close billing admission engine: %v", err)
				}
			}()
			session := connectRoutingServer(t, e, cfg, reg)
			for _, target := range []string{"auto", tc.provider} {
				args := map[string]any{"repo_id": "demo", "request_id": target, "task": "Inspect the brief", "allowed_paths": []string{brief}, "mode": "read_only", "data_class": "synthetic", "deadline_seconds": 900, "routing_profile": tc.profile, "execution_mode": "async", "target": target}
				out, err := callMCPTool(session, "delegate_task", args)
				if err != nil {
					t.Fatal(err)
				}
				id, ok := out["job_id"].(string)
				if !ok {
					t.Fatal(out)
				}
				waitBudget := admissionTimeout
				if deadline, ok := t.Deadline(); ok {
					waitBudget = min(waitBudget, time.Until(deadline)-time.Second)
				}
				ctx, cancel := context.WithTimeout(t.Context(), waitBudget)
				// Wait may return a nonterminal job with nil error on timeout.
				job, err := e.Wait(ctx, id, admissionTimeout)
				cancel()
				if err != nil || job.Status != model.Blocked || job.Reason != tc.reason || len(job.Attempts) != 0 || out["route_decision"] != nil {
					t.Errorf("target %s job %s returned status %q, reason %q, %d attempts, initial route %v, wait error %v (want %q, reason %q, zero attempts, no initial route)",
						target, id, job.Status, job.Reason, len(job.Attempts), out["route_decision"], err, model.Blocked, tc.reason)
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("rejected billing route started a worker")
			}
		})
	}
}

func TestSharedOpenCodeCooldownReportsUnknownBalance(t *testing.T) {
	for _, scope := range []string{"model", "pool"} {
		t.Run(scope, func(t *testing.T) { checkCooldownQuota(t, scope) })
	}
}

func checkCooldownQuota(t *testing.T, scope string) {
	t.Helper()
	now := time.Now().UTC()
	db, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := model.Capability{Provider: "opencode", Model: "beam-free", Speed: "fast", Status: "available"}
	prior := model.Job{ID: "prior", RepoID: "demo", Status: model.Failed, CreatedAt: now, Attempts: []model.Attempt{{Number: 1, Provider: c.Provider, Model: c.Model, Code: "RATE_LIMIT", ProviderRateLimitScope: scope, HealthScope: scope, FinishedAt: &now, RetryAfterMS: 300000}}}
	if _, err := db.Insert([]model.Job{prior}, ""); err != nil {
		t.Fatal(err)
	}
	cfg := model.Config{Repositories: map[string]model.Repo{"demo": {Providers: []string{c.Provider}}}}
	reg := providers.Registry{Candidates: []model.Capability{c}}
	e, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, reg)
	out, err := callMCPTool(session, "list_capabilities", map[string]any{"repo_id": "demo", "include_quota": true, "provider": "opencode"})
	if err != nil {
		t.Fatal(err)
	}
	until := now.Add(5 * time.Minute)
	found := false
	for _, raw := range out["quota"].([]any) {
		q := raw.(map[string]any)
		if q["health_scope"] != scope {
			continue
		}
		found = true
		if q["state"] != "UNKNOWN" || q["remaining"] != nil || q["window_minutes"] != nil || q["reason"] != "RATE_LIMIT" || q["retry_at"] != until.Format(time.RFC3339Nano) || q["reset_at"] != nil {
			t.Errorf("public quota %v", q)
		}
	}
	if !found {
		t.Fatal("missing shared gate")
	}
	task := model.Task{Mode: "read_only", DataClass: "synthetic", RoutingProfile: "quality", DeadlineSeconds: 900}
	for _, at := range []time.Time{now, until} {
		_, worker := e.EvaluateAutoRoute("demo", "coding", nil, task, at)
		if (worker != nil) != at.Equal(until) {
			t.Fatalf("unexpected worker at %s: %v", at, worker)
		}
	}
	route := out["routing_preview"].([]any)[0].(map[string]any)
	if route["reason"] != "COOLDOWN" || route["retry_at"] != until.Format(time.RFC3339Nano) {
		t.Fatal(route)
	}
}

func TestProfileReplayAfterQuotaChange(t *testing.T) {
	for _, profile := range []string{"quality", "price_performance", "price"} {
		t.Run(profile, func(t *testing.T) { checkQueuedProfile(t, profile, true) })
	}
}
