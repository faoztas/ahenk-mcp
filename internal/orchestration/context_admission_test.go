// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/providers"
)

func TestRepositoryContextAdmission(t *testing.T) {
	e, _ := setupTestEngine(t)
	e.mu.Lock()
	repo := e.cfg.Repositories["test-repo"]
	repo.AllowedPaths = []string{"value.go"}
	repo.TrustedLocal = &model.TrustedLocalPolicy{WritePaths: repo.AllowedPaths, GoChecks: map[string]string{"verify": "TestValue"}}
	e.cfg.Repositories["test-repo"] = repo
	e.mu.Unlock()
	for _, id := range []string{"", "objective"} {
		j, err := e.Submit(model.Submission{RepoID: "test-repo", RequestID: id, Task: model.Task{Objective: "Answer the objective"}})
		if err != nil || j.RepositoryContextAuthorized || j.Task.Mode != "read_only" {
			t.Fatalf("objective-only submission: %s %v", j.Task.Mode, err)
		}
	}
	task := model.Task{Objective: "Change the value", Mode: "patch", ExecutionProfile: model.TrustedLocalProfile, AllowedPaths: repo.AllowedPaths, Acceptance: []model.Check{{ID: "criterion", Description: "Value is correct", CheckID: "verify"}}}
	for _, class := range []string{"", "synthetic"} {
		task.DataClass = class
		single, err := e.Submit(model.Submission{RepoID: "test-repo", RequestID: "trusted", Task: task})
		if class == "" && err == nil || class != "" && (err != nil || !single.RepositoryContextAuthorized) {
			t.Fatalf("trusted classification %q: %v", class, err)
		}
		parent, err := e.SubmitBatch(model.Batch{RepoID: "test-repo", RequestID: "batch", Items: []model.Item{{Key: "write", Task: task}}})
		if class == "" {
			if err == nil {
				t.Fatal("batch admitted unclassified worktree")
			}
			continue
		}
		if err != nil || !parent.RepositoryContextAuthorized || len(parent.Children) != 1 {
			t.Fatal("classified batch", err)
		}
		child, err := e.Get(parent.Children[0])
		if err != nil || !child.RepositoryContextAuthorized {
			t.Fatal("batch lost child provenance", err)
		}
	}
}

func TestTrustedCLIClassifiedSnapshotStopsBeforeWorker(t *testing.T) {
	root := canonicalTempDir(t)
	for name, body := range map[string]string{"go.mod": "module fixture", "value.go": "package fixture", "value_test.go": "package fixture // pii_classified"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setupTestGitRepo(t, root)
	policy := &model.TrustedLocalPolicy{WritePaths: []string{"value.go"}, GoChecks: map[string]string{"verify": "TestValue"}}
	task := model.Task{Objective: "Change value", Mode: "patch", DataClass: "synthetic", ExecutionProfile: model.TrustedLocalProfile, AllowedPaths: []string{"go.mod", "value.go", "value_test.go"}, Acceptance: []model.Check{{ID: "value", Description: "Verify value", CheckID: "verify"}}}
	repo := model.Repo{Root: root, AllowedPaths: task.AllowedPaths, TrustedLocal: policy}
	if fault := task.Validate(repo); fault != nil {
		t.Fatal(fault)
	}
	s, err := execution.Capture(t.Context(), repo, task)
	if err != nil {
		t.Fatal(err)
	}
	files, err := s.Context(task.AllowedPaths)
	if err != nil {
		t.Fatal(err)
	}
	for provider, modelID := range map[string]string{"codex": "gpt-6.1-sol", "claude": "claude-sonnet-5-5"} {
		t.Run(provider, func(t *testing.T) {
			dir := canonicalTempDir(t)
			bin := filepath.Join(dir, provider)
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n: > \"$0.started\"\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			e := Engine{reg: providers.New(model.Config{Providers: []model.ProviderConfig{{ID: provider, Model: modelID, Path: bin}}})}
			attempt := filepath.Join(dir, "attempt")
			if err := execution.NewAttemptDir(attempt); err != nil {
				t.Fatal(err)
			}
			c := model.Capability{Provider: provider, Model: modelID, Status: "available", Mode: "cli"}
			_, _, checks, err := e.runTrustedImplementation(t.Context(), attempt, c, task, s, files, policy, nil)
			var fault *model.Fault
			if !errors.As(err, &fault) || fault.Code != "POLICY_DENIED" || len(checks) != 1 || checks[0].Status != model.NotRun {
				t.Fatal("trusted snapshot preflight", err, checks)
			}
			if _, err := os.Stat(bin + ".started"); !os.IsNotExist(err) {
				t.Fatal("worker launched before preflight", err)
			}
		})
	}
}

func TestObjectiveOnlyWorkerCostScope(t *testing.T) {
	e, _ := setupTestEngine(t)
	c := model.Capability{Provider: "codex", Model: "gpt-6.1-sol", Mode: "cli", Status: "available", Speed: "fast", AttestedAccount: "fixture", Fingerprint: model.Hash([]byte("worker"))}
	c.Cost = &model.CostEvidence{Policy: "SUBSCRIPTION_ONLY", Status: "ZERO_COST_VERIFIED", Documented: "VERIFIED", RuntimeVerified: "VERIFIED", Account: "fixture"}
	c.Cost.VerifiedRoute = fixtureCostRoute(c, model.Task{Mode: "read_only", DataClass: "synthetic"})
	e.mu.Lock()
	repo := e.cfg.Repositories["test-repo"]
	repo.Providers = []string{"codex"}
	e.cfg.Repositories["test-repo"] = repo
	e.reg.Candidates = []model.Capability{c}
	e.runReadOnly = func(_ providers.Registry, _ context.Context, _ string, _ model.Capability, task model.Task, files map[string]string, _ []model.Handoff) (execution.FixtureInput, error) {
		if task.Mode != "read_only" || len(files) != 0 || len(task.AllowedPaths) != 0 {
			return execution.FixtureInput{}, errors.New("unexpected worker scope")
		}
		return execution.FixtureInput{Summary: "ok"}, nil
	}
	e.mu.Unlock()
	for _, profile := range []model.RoutingProfile{"quality", "price"} {
		j, initial, err := e.SubmitAutoRouted(model.Submission{RepoID: "test-repo", RequestID: string(profile), Task: model.Task{Objective: "Answer question", RoutingProfile: profile}}, "coding", nil)
		if err != nil {
			t.Fatal(err)
		}
		done, err := e.Wait(t.Context(), j.ID, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if profile == "price" {
			if initial != nil || len(done.Attempts) != 0 || done.Reason != "PRICE_EVIDENCE_REQUIRED" {
				t.Error("scoped read receipt admitted objective-only price route", done.Reason)
			}
			continue
		}
		if initial == nil || done.Status != model.Completed || len(done.Attempts) != 1 {
			t.Fatal("quality dispatch", done.Status, done.Reason)
		}
		a := done.Attempts[0]
		if a.EffectiveScope == nil || !a.EffectiveScope.ObjectiveOnly || a.EffectiveScope.Mode != "read_only" || a.DeadlineAt.Sub(a.StartedAt) != 112500*time.Millisecond || done.Result == nil {
			t.Fatal("attempt scope or budget", a)
		}
		for _, cost := range []*model.CostEvidence{a.Cost, done.Result.Cost} {
			if cost != nil && (cost.VerifiedRoute != nil || cost.RuntimeVerified == "VERIFIED") {
				t.Error("worker inherited scoped receipt")
			}
		}
	}
}

func TestLegacyApprovedPrivateReplayChecksCurrentGrant(t *testing.T) {
	e := validatedIntentEngine(t, 0)
	sub := model.Submission{RepoID: "test-repo", RequestID: "historical-read", Task: model.Task{
		Objective: "Describe the file", Acceptance: []model.Check{{ID: "describe", Description: "Give one fact"}},
		Mode: "read_only", DataClass: model.PrivateSourceData, AllowedPaths: []string{"value.go"},
	}}
	repo := e.cfg.Repositories[sub.RepoID]
	repo.PrivateSource = &model.PrivateSourcePolicy{
		ExpiresAt: time.Now().Add(time.Hour), Files: map[string]string{"value.go": model.Hash([]byte("package sample"))},
		Briefs: []string{model.PrivateBriefDigest(sub.Objective, sub.Acceptance)},
		Routes: []model.PrivateRoute{{Provider: "opencode", Model: "fixture", DataHandlingReviewed: true}},
	}
	e.cfg.Repositories[sub.RepoID] = repo
	if fault := sub.Task.Validate(repo); fault != nil {
		t.Fatal(fault)
	}
	old := model.Job{ID: "old", RepoID: sub.RepoID, RequestID: sub.RequestID, Task: sub.Task,
		Status: model.Completed, PolicyDigest: repo.PolicyDigest(), CreatedAt: time.Now().UTC()}
	if _, err := e.db.Insert([]model.Job{old}, model.SubmissionIntentDigest(sub)); err != nil {
		t.Fatal(err)
	}
	e.jobs[old.ID] = old
	for _, class := range []string{model.PrivateSourceData, ""} {
		sub.DataClass = class
		j, err := e.Submit(sub)
		if err != nil || j.ID != old.ID || j.Status != model.Completed {
			t.Fatalf("legacy replay for class %q: job %s, %v", class, j.ID, err)
		}
	}
	revoked := false
	repo.PrivateSource.OwnerConsent = &revoked
	for _, class := range []string{model.PrivateSourceData, ""} {
		sub.DataClass = class
		_, err := e.Submit(sub)
		var fault *model.Fault
		if !errors.As(err, &fault) || fault.Code != "NOT_FOUND" {
			t.Fatalf("revoked replay for class %q: %v", class, err)
		}
	}
}

func TestCLIReceiptMatchesDispatchedScope(t *testing.T) {
	for provider, id := range map[string]string{"codex": "gpt-6.1-sol", "claude": "claude-sonnet-5-5"} {
		for _, objective := range []bool{false, true} {
			for _, receiptObjective := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/task-%t/receipt-%t", provider, objective, receiptObjective), func(t *testing.T) {
					e, dir := setupTestEngine(t)
					root, err := filepath.EvalSymlinks(dir)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(root, "value.go"), []byte("package value"), 0600); err != nil {
						t.Fatal(err)
					}
					setupTestGitRepo(t, root)
					bin := filepath.Join(canonicalTempDir(t), provider)
					script := "#!/bin/sh\n[ \"$1\" = -c ] && exit 1\ncat >/dev/null\n"
					if provider == "claude" {
						script += `echo '{"subtype":"success","result":"done","session_id":"fixture"}'`
					} else {
						script += `echo '{"type":"thread.started","thread_id":"fixture"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"done"}}'
echo '{"type":"turn.completed"}'`
					}
					if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
						t.Fatal(err)
					}
					reg := providers.New(model.Config{Providers: []model.ProviderConfig{{ID: provider, Model: id, Path: bin}}})
					fp, err := providers.Fingerprint(bin)
					if err != nil {
						t.Fatal(err)
					}
					c := model.Capability{Provider: provider, Model: id, Mode: "cli", Status: "available", Speed: "fast", AttestedAccount: "fixture", Fingerprint: fp}
					c.Cost = &model.CostEvidence{Policy: "SUBSCRIPTION_ONLY", Status: "ZERO_COST_VERIFIED", Documented: "VERIFIED", RuntimeVerified: "VERIFIED", Account: "fixture"}
					c.Cost.VerifiedRoute = fixtureCostRoute(c, model.Task{Mode: "read_only", DataClass: "synthetic", ObjectiveOnlyInput: receiptObjective})
					started := make(chan bool, 1)
					release := make(chan struct{})
					defer close(release)
					e.mu.Lock()
					repo := e.cfg.Repositories["test-repo"]
					repo.Root = root
					repo.Providers = []string{provider}
					e.cfg.Repositories["test-repo"] = repo
					reg.Candidates = []model.Capability{c}
					e.reg = reg
					e.runReadOnly = func(reg providers.Registry, ctx context.Context, dir string, c model.Capability, task model.Task, files map[string]string, handoffs []model.Handoff) (execution.FixtureInput, error) {
						started <- task.ObjectiveOnlyInput == objective && (len(files) == 0) == objective
						select {
						case <-release:
						case <-ctx.Done():
							return execution.FixtureInput{}, ctx.Err()
						}
						return reg.Run(ctx, dir, c, task, files, handoffs)
					}
					e.mu.Unlock()
					task := model.Task{Mode: "read_only", Objective: "Describe value", RoutingProfile: "quality", Acceptance: []model.Check{{ID: "value", Description: "Describe value"}}}
					if !objective {
						task.DataClass = "synthetic"
						task.AllowedPaths = []string{"value.go"}
					}
					j, _, err := e.SubmitAutoRouted(model.Submission{RepoID: "test-repo", RequestID: "scope", Task: task}, "coding", nil)
					if err != nil {
						t.Fatal(err)
					}
					select {
					case ok := <-started:
						if !ok {
							t.Fatal("unexpected adapter input")
						}
					case <-time.After(5 * time.Second):
						pending, _ := e.Get(j.ID)
						t.Fatalf("adapter did not start: %s %s %+v", pending.Status, pending.Reason, pending.Route)
					}
					check := func(stage string, cost *model.CostEvidence) {
						t.Helper()
						if objective == receiptObjective {
							if cost == nil || cost.VerifiedRoute == nil || *cost.VerifiedRoute != *c.Cost.VerifiedRoute {
								t.Errorf("missing matching %s receipt", stage)
							}
						} else if cost != nil && (cost.VerifiedRoute != nil || cost.RuntimeVerified == "VERIFIED") {
							t.Errorf("cross-scope %s receipt", stage)
						}
					}
					rows, err := e.db.All()
					if err != nil || len(rows) != 1 || len(rows[0].Attempts) != 1 || len(rows[0].Route) != 1 {
						t.Fatal("missing pending decision", err)
					}
					check("decision", rows[0].Route[0].Cost)
					check("pending", rows[0].Attempts[0].Cost)
					release <- struct{}{}
					j, err = e.Wait(t.Context(), j.ID, 5*time.Second)
					if err != nil || j.Status != model.Completed {
						t.Fatal("fixture completion", j.Status, j.Reason, err)
					}
					rows, err = e.db.All()
					if err != nil || len(rows) != 1 || rows[0].Result == nil {
						t.Fatal("missing durable result", err)
					}
					actual := rows[0].Attempts[0]
					if actual.ObservedInput == nil || provider == "codex" && (actual.Codex == nil || !actual.Codex.TerminalVerified) || provider == "claude" && (actual.Claude == nil || !actual.Claude.TerminalVerified) {
						t.Fatal("missing worker observation")
					}
					check("final attempt", actual.Cost)
					check("result", rows[0].Result.Cost)
				})
			}
		}
	}
}
