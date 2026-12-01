// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/providers"
)

func TestOpenCodeRotatedRouteInvalidatesAdmission(t *testing.T) {
	t.Run("older_refresh_cannot_restore_revoked_route", func(t *testing.T) {
		e, _ := setupTestEngine(t)
		sub := identitySubmission(t)
		sub.Mode, sub.ExecutionProfile, sub.RoutingProfile, sub.DeadlineSeconds = "read_only", "analysis", "quality", 900
		sub.TaskClass = ""
		fixture, _ := profileFixture(time.Now())
		c := fixture.reg.Candidates[2]
		c.OpenCodeCatalogSHA256 = model.Hash([]byte("old observation"))
		started, release := make(chan struct{}), make(chan struct{})
		var n atomic.Int32
		e.mu.Lock()
		e.active["hold-1"], e.active["hold-2"] = func() {}, func() {}
		e.reg.RefreshOpenCode = func(ctx context.Context) ([]model.Capability, error) {
			if n.Add(1) == 1 {
				close(started)
				select {
				case <-release:
					return []model.Capability{c}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("revoked")
		}
		e.mu.Unlock()
		type submissionResult struct {
			route *model.InitialRoute
			err   error
		}
		result := make(chan submissionResult, 1)
		go func(old model.Submission) {
			_, r, err := e.SubmitAutoRouted(old, "coding", nil)
			result <- submissionResult{r, err}
		}(sub)
		<-started
		sub.RequestID = "later"
		_, later, err := e.SubmitAutoRouted(sub, "coding", nil)
		close(release)
		old := <-result
		if old.err != nil || err != nil || old.route != nil || later != nil {
			t.Fatalf("old snapshot restored: older=%+v later=%+v err=%v/%v", old.route, later, old.err, err)
		}
	})
	t.Run("legacy_terminal_receipt_is_historical", func(t *testing.T) {
		e, _ := setupTestEngine(t)
		sub := identitySubmission(t)
		sub.ObjectiveOnly = false // The fixture receipt covers the repository-scoped task.
		sub.Mode, sub.ExecutionProfile, sub.TaskClass, sub.RoutingProfile = "read_only", "analysis", "", "price"
		sub.DeadlineSeconds = 900
		now := time.Now().UTC()
		f, _ := profileFixture(now)
		c := f.reg.Candidates[2]
		c.OpenCodeCatalogSHA256 = model.Hash([]byte("new catalog"))
		receipt := *c.Cost
		scope, zero := sub.Task.AttemptScope(), 0.0
		a := model.Attempt{EffectiveScope: &scope, Provider: c.Provider, Model: c.Model, Fingerprint: c.Fingerprint,
			OpenCodeEndpoint: c.OpenCodeEndpoint, OpenCodeTransport: c.OpenCodeTransport, OpenCodeAccount: c.OpenCodeAccount,
			FinishedAt: &now, StartedAt: now.Add(-time.Second), Cost: &receipt,
			OpenCode: &model.OpenCodeRunEvidence{Model: c.Model, PromptSent: true, GuardVerified: true, TerminalVerified: true, ReportedCost: &zero}}
		insertTestJob(t, e, model.Job{ID: "historical", RepoID: sub.RepoID, Status: model.Completed, CreatedAt: now, Attempts: []model.Attempt{a}})
		c.Cost = &model.CostEvidence{Policy: "FREE_ONLY", Status: "CATALOG_PREFLIGHT_REQUIRED", Account: model.OpenCodeAnonymous}
		e.mu.Lock()
		e.reg.Candidates = []model.Capability{c}
		e.active["hold-1"], e.active["hold-2"] = func() {}, func() {}
		e.mu.Unlock()
		_, route, err := e.SubmitAutoRouted(sub, "coding", nil)
		if err != nil || route != nil {
			t.Fatalf("historical terminal receipt admitted on changed catalog: route=%+v err=%v", route, err)
		}
	})
	for _, name := range []string{"new_model", "catalog", "endpoint", "fingerprint", "transport", "price", "empty", "refresh_error", "pin", "legacy_removed", "legacy_repriced", "other_task_scope", "unreported_actual", "wrong_runtime_receipt", "model_429_after_restart"} {
		t.Run(name, func(t *testing.T) {
			e, dir := setupTestEngine(t)
			if err := os.WriteFile(filepath.Join(dir, "brief.txt"), []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			setupTestGitRepo(t, dir)
			sub := identitySubmission(t)
			sub.ObjectiveOnly = false // The fixture receipt covers the repository-scoped task.
			sub.Mode, sub.ExecutionProfile, sub.TaskClass, sub.RoutingProfile = "read_only", "analysis", "", "price"
			sub.AllowedPaths = []string{"brief.txt"}
			sub.DeadlineSeconds = 900
			f, _ := profileFixture(time.Now())
			a := f.reg.Candidates[2]
			a.Model = "opencode/original"
			if name == "fingerprint" {
				a.Model = glModel
			}
			a.OpenCodeCatalogSHA256 = model.Hash([]byte(a.Model))
			if name != "legacy_removed" && name != "legacy_repriced" {
				a.OpenCodeTransport = model.OpenCodeNativeReadAsk
				a.Fingerprint = "01a3c90a9de90d2d350e6f618e392d63a234bc2edc482062f1581fbf3ab03b53"
			}
			a.Cost.VerifiedRoute = fixtureCostRoute(a, sub.Task)
			a.Cost.VerifiedRoute.OpenCodeCatalogSHA256 = a.OpenCodeCatalogSHA256
			b := a
			b.Model = "opencode/replacement"
			b.OpenCodeCatalogSHA256 = model.Hash([]byte(b.Model))
			copyCost := *a.Cost
			b.Cost = &copyCost
			b.Cost.VerifiedRoute = fixtureCostRoute(b, sub.Task)
			b.Cost.VerifiedRoute.OpenCodeCatalogSHA256 = b.OpenCodeCatalogSHA256
			after := []model.Capability{a}
			expected := ""
			var fetchErr error
			switch name {
			case "new_model", "unreported_actual", "wrong_runtime_receipt":
				after, expected = []model.Capability{b}, b.Model
			case "pin", "legacy_removed":
				sub.PreferredProvider, sub.PreferredModel = "opencode", a.Model
				after = []model.Capability{b}
			case "catalog":
				after[0].OpenCodeCatalogSHA256 = model.Hash([]byte("rotated"))
			case "endpoint":
				after[0].OpenCodeEndpoint = "https://example.invalid"
			case "fingerprint":
				after[0].Fingerprint = f.reg.Candidates[2].Fingerprint
			case "transport":
				after[0].OpenCodeTransport = model.OpenCodeStateless
			case "price", "legacy_repriced":
				if name == "legacy_repriced" {
					sub.PreferredProvider, sub.PreferredModel = "opencode", a.Model
				}
				cost := *a.Cost
				cost.Policy = "METERED"
				after[0].Cost = &cost
			case "empty":
				after = nil
			case "refresh_error":
				fetchErr = errors.New("catalog unavailable")
			case "other_task_scope":
				b.Cost.VerifiedRoute.Scope.NativeChild = true
				after = []model.Capability{b}
			case "model_429_after_restart":
				after, expected = []model.Capability{a, b}, b.Model
			}

			var calls atomic.Int32
			refresh := func(ctx context.Context) ([]model.Capability, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("refresh has no deadline")
				}
				if calls.Add(1) == 1 {
					return []model.Capability{a}, nil
				}
				return after, fetchErr
			}
			runner := func(_ providers.Registry, _ context.Context, _ string, c model.Capability, _ model.Task, _ map[string]string, _ []model.Handoff) (execution.FixtureInput, error) {
				zero := 0.0
				ev := &model.OpenCodeRunEvidence{Model: c.Model, PromptSent: true, GuardVerified: true, TerminalVerified: true, ReportedCost: &zero, InputTokens: 2, OutputTokens: 2, NativeFinish: "stop"}
				actual := *c.Cost
				actual.VerifiedRoute = fixtureCostRoute(c, sub.Task)
				actual.VerifiedRoute.OpenCodeCatalogSHA256 = c.OpenCodeCatalogSHA256
				ev.Cost = &actual
				if name == "wrong_runtime_receipt" {
					actual.VerifiedRoute.Endpoint = "https://example.invalid"
				}
				if name == "unreported_actual" {
					ev.Cost = nil
					ev.ReportedCost = nil
				}
				return execution.FixtureInput{Summary: "offline worker", OpenCode: ev}, nil
			}
			root, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			e.mu.Lock()
			repo := e.cfg.Repositories[sub.RepoID]
			repo.Root = root
			e.cfg.Repositories[sub.RepoID] = repo
			e.reg.RefreshOpenCode = refresh
			e.runReadOnly = runner
			e.active["hold-1"], e.active["hold-2"] = func() {}, func() {}
			e.mu.Unlock()
			if name == "model_429_after_restart" {
				at := time.Now().UTC()
				fault := model.Attempt{Number: 1, Provider: a.Provider, Model: a.Model, Fingerprint: a.Fingerprint, OpenCodeCatalogSHA256: a.OpenCodeCatalogSHA256, OpenCodeTransport: a.OpenCodeTransport, OpenCodeAccount: a.OpenCodeAccount, OpenCodeEndpoint: a.OpenCodeEndpoint, ProviderRateLimitScope: "model", Code: "RATE_LIMIT", FinishedAt: &at, RetryAfterMS: (18 * time.Hour).Milliseconds()}
				e.mu.Lock()
				e.openCodeHistory.Apply(&fault)
				if err := e.commitOpenCodeCircuit(&fault, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				e.mu.Unlock()
				insertTestJob(t, e, model.Job{ID: "old-limit", RepoID: sub.RepoID, Status: model.Failed, CreatedAt: at, Attempts: []model.Attempt{fault}})
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				e, err = New(e.cfg, e.db, e.reg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { e.Close() })
				e.mu.Lock()
				e.runReadOnly = runner
				e.active["hold-1"], e.active["hold-2"] = func() {}, func() {}
				e.mu.Unlock()
			}
			job, initial, err := e.SubmitAutoRouted(sub, "coding", nil)
			if err != nil {
				t.Fatal(err)
			}
			if name == "model_429_after_restart" {
				if initial != nil {
					t.Fatalf("cooled model selected at submit: %+v", initial)
				}
			} else if initial == nil || initial.Model != a.Model {
				t.Fatalf("submit did not use current initial route: %+v", initial)
			}
			e.mu.Lock()
			delete(e.active, "hold-1")
			delete(e.active, "hold-2")
			e.mu.Unlock()
			done, err := e.Wait(context.Background(), job.ID, 15*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 {
				t.Fatalf("refresh count %d; status=%s/%s", calls.Load(), done.Status, done.Reason)
			}
			if expected == "" {
				if len(done.Attempts) != 0 || !model.Terminal(done.Status) || done.Reason == "" {
					t.Fatalf("stale route spawned or no reason: %+v", done)
				}
			} else if len(done.Attempts) != 1 || done.Status != model.Completed || done.Attempts[0].Model != expected || done.Attempts[0].OpenCodeCatalogSHA256 != b.OpenCodeCatalogSHA256 {
				t.Fatalf("wrong fallback or receipt: %s/%s attempts=%+v routes=%+v", done.Status, done.Reason, done.Attempts, done.Route)
			} else if (name == "unreported_actual" || name == "wrong_runtime_receipt") && done.Attempts[0].Cost.RuntimeVerified != "UNKNOWN" {
				t.Fatalf("prior receipt substituted for missing actual cost: %+v", done.Attempts[0].Cost)
			}
			if name == "new_model" {
				if err := e.Close(); err != nil {
					t.Fatal(err)
				}
				restored, err := New(e.cfg, e.db, e.reg)
				if err != nil {
					t.Fatal(err)
				}
				defer restored.Close()
				replayed, _, err := restored.SubmitAutoRouted(sub, "coding", nil)
				if err != nil || replayed.ID != done.ID || len(replayed.Attempts) != 1 || calls.Load() != 2 {
					t.Fatalf("replay rerouted after restart: %v %+v", err, replayed)
				}
				attempt := replayed.Attempts[0]
				if attempt.Cost == nil || attempt.Cost.VerifiedRoute == nil || attempt.OpenCode.Cost == nil || *attempt.Cost.VerifiedRoute != *b.Cost.VerifiedRoute || !verifiedFreeReceipt(attempt.Cost) {
					t.Fatalf("lost bound terminal receipt: %+v", attempt.Cost)
				}
				// Only the persisted terminal is now available to the price profile.
				b.Cost = openCodeAttemptCost(b)
				after = []model.Capability{b}
				restored.mu.Lock()
				restored.active["hold-1"], restored.active["hold-2"] = func() {}, func() {}
				restored.mu.Unlock()
				sub.RequestID = "after-restart"
				_, route, err := restored.SubmitAutoRouted(sub, "coding", nil)
				if err != nil || route == nil || route.Model != b.Model {
					t.Fatalf("same catalog receipt lost at restart: %v %+v", err, route)
				}
				after[0].OpenCodeCatalogSHA256 = model.Hash([]byte("later catalog"))
				sub.RequestID = "after-rotation"
				_, route, err = restored.SubmitAutoRouted(sub, "coding", nil)
				if err != nil || route != nil {
					t.Fatalf("receipt survived catalog rotation: %v %+v", err, route)
				}
			}
			if name == "new_model" {
				snapshot := e.CandidatesSnapshot()
				if len(snapshot) != 1 || snapshot[0].Model != b.Model {
					t.Fatalf("missing rotated catalog: %+v", snapshot)
				}
				snapshot[0].Model = "mutated"
				snapshot[0].Cost.VerifiedRoute.Endpoint = "mutated"
				snapshot[0].Quality[0].Tier = 0
				fresh := e.CandidatesSnapshot()[0]
				if fresh.Model != b.Model || fresh.Cost.VerifiedRoute.Endpoint != model.OpenCodeFreeEndpoint || fresh.Quality[0].Tier == 0 {
					t.Fatal("snapshot exposed mutable scheduler state")
				}
			}
			for _, d := range done.Route {
				if d.QuotaRemaining != nil || d.HeadroomPercent != 0 {
					t.Fatalf("inferred quota: %+v", d)
				}
			}
			for _, q := range e.Quota("opencode") {
				if q.Remaining != nil {
					t.Fatal("invented OpenCode percentage")
				}
			}
		})
	}
}

func TestOpenCodeStaticExactPin(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		reprice         bool
		want            string
	}{
		{"opencode", "missing", false, ""},
		{"opencode-native", "missing", false, ""},
		{"", "opencode-native/missing", false, ""},
		{"opencode-native", "beam-free", true, ""},
		{"opencode-native", "opencode-native/beam-free", false, "opencode"},
		{"", "", true, "agy"},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			now := capacityClock
			e, j := profileFixture(now)
			j.RoutingProfile, j.Task.RoutingProfile = "price", "price"
			j.Task.PreferredProvider, j.Task.PreferredModel = tc.provider, tc.model
			if tc.reprice {
				e.reg.Candidates[2].Cost.Policy = "METERED"
			}
			_, preview := e.EvaluateAutoRoute("demo", "coding", nil, j.Task, now)
			got, _ := e.route(&j, now)
			var pre string
			if preview != nil {
				pre = preview.Provider
			}
			if pre != tc.want || got.Provider != tc.want {
				t.Fatalf("preview=%q dispatch=%q want=%q", pre, got.Provider, tc.want)
			}
		})
	}
}

func TestPlannedOpenCodePin(t *testing.T) {
	parent, repo := testPlanningParent()
	parent.Task.PreferredProvider, parent.Task.PreferredModel = "opencode-native", "missing"
	planner := planningTask(parent.Task, true)
	if openCodeTaskPin(planner) != "opencode/missing" {
		t.Error("planner dropped explicit model pin")
	}
	children, err := buildPlan(parent, repo, testPlan, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, child := range children {
		if openCodeTaskPin(child.Task) != "opencode/missing" {
			t.Errorf("%s dropped explicit model pin", child.Key)
		}
	}
}

func TestCancelledSubmissionAdmission(t *testing.T) {
	e, _ := setupTestEngine(t)
	sub := identitySubmission(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.reg.RefreshOpenCode = func(observer context.Context) ([]model.Capability, error) {
		cancel()
		<-observer.Done()
		return nil, observer.Err()
	}
	if _, err := e.SubmitRoutedContext(ctx, sub, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("admission error = %v", err)
	}
	rows, err := e.db.All()
	if err != nil || len(rows) != 0 {
		t.Fatalf("cancelled admission persisted %d jobs: %v", len(rows), err)
	}
	e.reg.RefreshOpenCode = nil
	job, err := e.Submit(sub)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := New(e.cfg, e.db, providers.Registry{})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	replay, err := restored.SubmitRoutedContext(ctx, sub, nil)
	if err != nil || replay.ID != job.ID {
		t.Fatalf("cancelled replay lost durable receipt: %q, %v", replay.ID, err)
	}
}

func TestBatchReceiverCatalogAdmission(t *testing.T) {
	e, _ := setupTestEngine(t)
	task := identitySubmission(t).Task
	batch := model.Batch{RepoID: "test-repo", RequestID: "receiver-admission", DeadlineSeconds: 1, Items: []model.Item{{Key: "receive", Task: task}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	called := false
	_, err := e.SubmitBatchContext(ctx, batch, func(observer context.Context) ([]model.OpenCodeRoute, error) {
		called = true
		deadline, ok := observer.Deadline()
		if !ok || time.Until(deadline) > time.Second {
			t.Fatal("receiver catalog did not inherit the batch deadline")
		}
		cancel()
		return nil, observer.Err()
	})
	if !called || !errors.Is(err, context.Canceled) {
		t.Fatalf("receiver admission ran=%t, error=%v", called, err)
	}
	rows, err := e.db.All()
	if err != nil || len(rows) != 0 {
		t.Fatalf("cancelled batch persisted %d jobs: %v", len(rows), err)
	}
}
