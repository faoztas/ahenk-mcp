// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/providers/testdata/providerfixture"
)

func TestOpenCodeNativeReceiptSurvivesRestartUntilRotation(t *testing.T) {
	// The receipt fixture also runs on hosts without a writable Go build cache.
	t.Setenv("GOCACHE", os.DevNull)
	c, out := providerfixture.NativeReceipt(t)
	if c.Cost.VerifiedRoute != nil || out.OpenCode == nil || out.OpenCode.Cost == nil || out.OpenCode.Cost.VerifiedRoute == nil {
		t.Fatal("expected catalog-only admission and an independently minted native receipt")
	}
	e, dir := setupTestEngine(t)
	if err := os.WriteFile(filepath.Join(dir, "brief.txt"), []byte("synthetic context"), 0600); err != nil {
		t.Fatal(err)
	}
	setupTestGitRepo(t, dir)
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rotated atomic.Bool
	refresh := func(context.Context) ([]model.Capability, error) {
		current := c
		if rotated.Load() {
			current.OpenCodeCatalogSHA256 = model.Hash([]byte("different catalog entry"))
		}
		return []model.Capability{current}, nil
	}
	var calls atomic.Int32
	runner := func(_ providers.Registry, _ context.Context, _ string, selected model.Capability, task model.Task, _ map[string]string, _ []model.Handoff) (execution.FixtureInput, error) {
		calls.Add(1)
		if selected.Model != c.Model || selected.OpenCodeCatalogSHA256 != c.OpenCodeCatalogSHA256 || task.AttemptScope() != out.OpenCode.Cost.VerifiedRoute.Scope {
			t.Errorf("dispatched outside the native fixture scope: %s", selected.Model)
		}
		return out, nil
	}
	e.mu.Lock()
	repo := e.cfg.Repositories["test-repo"]
	repo.Root = root
	e.cfg.Repositories["test-repo"] = repo
	e.reg.RefreshOpenCode = refresh
	e.runReadOnly = runner
	e.mu.Unlock()
	sub := identitySubmission(t)
	sub.ObjectiveOnly = false // The native fixture reads brief.txt.
	sub.Mode, sub.ExecutionProfile, sub.TaskClass, sub.DeadlineSeconds = "read_only", "analysis", "", 900
	sub.AllowedPaths = []string{"brief.txt"}
	run := func(profile model.RoutingProfile, id string, wantWork bool) {
		t.Helper()
		sub.RequestID, sub.RoutingProfile = id, profile
		j, initial, err := e.SubmitAutoRouted(sub, "coding", nil)
		if err != nil {
			t.Fatal(err)
		}
		done, err := e.Wait(t.Context(), j.ID, 15*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if !wantWork {
			if initial != nil || done.Status != model.Blocked || done.Reason != "PRICE_EVIDENCE_REQUIRED" || len(done.Attempts) != 0 {
				t.Fatalf("stale receipt admitted: %+v %s/%s %d", initial, done.Status, done.Reason, len(done.Attempts))
			}
			return
		}
		if initial == nil || initial.Model != c.Model || done.Status != model.Completed || len(done.Attempts) != 1 || done.Result == nil || done.Result.Summary != "verified marker" {
			t.Fatalf("native receipt path: %+v %s/%s", initial, done.Status, done.Reason)
		}
		a := done.Attempts[0]
		if !OpenCodeVerifiedSuccess(a) || *a.Cost.VerifiedRoute != *out.OpenCode.Cost.VerifiedRoute || done.Result.Cost == nil || done.Result.Cost.VerifiedRoute == nil || *done.Result.Cost.VerifiedRoute != *out.OpenCode.Cost.VerifiedRoute {
			t.Fatalf("persisted terminal receipt differs from the native worker: %+v", a.Cost)
		}
	}
	run(model.RoutingProfileQuality, "native-receipt", true)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = New(e.cfg, e.db, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.mu.Lock()
	e.runReadOnly = runner
	e.mu.Unlock()
	run(model.RoutingProfilePrice, "same-catalog", true)
	rotated.Store(true)
	run(model.RoutingProfilePrice, "new-catalog", false)
	if calls.Load() != 2 {
		t.Fatalf("unexpected worker invocations: %d", calls.Load())
	}
}
