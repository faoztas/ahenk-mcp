// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPublicOpenCodeCatalogReceipt(t *testing.T) {
	cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{"demo": {Root: t.TempDir(), AllowedPaths: []string{"."}}}}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	hash := model.Hash([]byte("catalog"))
	for id, cat := range map[string]string{"verified": hash, "historical": "PRIVATE-CATALOG"} {
		receipt := &model.CostEvidence{VerifiedRoute: &model.CostRoute{Provider: "opencode", Model: "worker", OpenCodeCatalogSHA256: cat, Account: "PRIVATE-ACCOUNT"}}
		j := model.Job{ID: id, RequestID: id, RepoID: "demo", CreatedAt: now, Status: model.Completed, PolicyDigest: cfg.Repositories["demo"].PolicyDigest(), Task: model.Task{Objective: "PRIVATE-TASK"}, Result: &model.Result{Cost: receipt}, Attempts: []model.Attempt{{Number: 1, Provider: "opencode", Model: "worker", FinishedAt: &now, OpenCodeCatalogSHA256: cat, OpenCodeAccount: "PRIVATE-ACCOUNT", OpenCode: &model.OpenCodeRunEvidence{Cost: receipt}, Cost: receipt}}}
		if _, err := db.Insert([]model.Job{j}, id); err != nil {
			t.Fatal(err)
		}
	}
	e, err := orchestration.New(cfg, db, providers.Registry{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, providers.Registry{})
	for _, id := range []string{"verified", "historical"} {
		for _, tool := range []string{"get_job_status", "get_routing_audit", "get_job_result"} {
			args := map[string]any{"job_id": id}
			key := "execution_attempts"
			if tool == "get_job_result" {
				args["view"] = "route"
				key = "attempts"
			}
			out, err := callMCPTool(session, tool, args)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(out)
			if err != nil || strings.Contains(string(wire), "PRIVATE-") {
				t.Fatalf("%s exposed private data", tool)
			}
			a := out[key].([]any)[0].(map[string]any)
			if id == "verified" {
				if a["provider"] != "opencode" || a["model"] != "worker" || a["opencode_catalog_sha256"] != hash {
					t.Errorf("%s missing catalog/worker binding", tool)
				}
				if tool == "get_job_result" {
					r := a["cost"].(map[string]any)["verified_route"].(map[string]any)
					if r["opencode_catalog_sha256"] != hash || r["model"] != "worker" {
						t.Error("missing receipt catalog/worker binding")
					}
				}
			}
		}
	}
}

func TestCatalogRotationPublicInventoryAndHistory(t *testing.T) {
	cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{
		"demo":  {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"opencode"}},
		"other": {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"codex"}},
	}}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const pin = "01a3c90a9de90d2d350e6f618e392d63a234bc2edc482062f1581fbf3ab03b53"
	const historical = "opencode/receipt.alpha"
	cap := model.Capability{Provider: "opencode", Model: "opencode/current.beta", Mode: "tool_free", Status: "available", Fingerprint: pin, AttestedAccount: model.OpenCodeAnonymous,
		OpenCodeAccount: model.OpenCodeAnonymous, OpenCodeTransport: model.OpenCodeNativeReadAsk, OpenCodeEndpoint: model.OpenCodeFreeEndpoint, OpenCodeCatalogSHA256: model.Hash([]byte("current")),
		Cost: &model.CostEvidence{Policy: "FREE_ONLY", Status: "CATALOG_PREFLIGHT_REQUIRED", Account: model.OpenCodeAnonymous}}
	scope := model.AttemptScope{Mode: "read_only", DataClass: "synthetic"}
	cost := &model.CostEvidence{Policy: "FREE_ONLY", Status: "ZERO_PRICE_CATALOG", Account: model.OpenCodeAnonymous, Documented: "VERIFIED", RuntimeVerified: "VERIFIED",
		VerifiedRoute: &model.CostRoute{Provider: "opencode", Model: historical, Adapter: "tool_free", Fingerprint: pin, Transport: model.OpenCodeNativeReadAsk, Endpoint: model.OpenCodeFreeEndpoint, Account: model.OpenCodeAnonymous, OpenCodeCatalogSHA256: model.Hash([]byte("historic")), Scope: scope}}
	now, zero := time.Now().UTC(), 0.0
	attempt := model.Attempt{Provider: "opencode", Model: historical, Fingerprint: pin, OpenCodeAccount: model.OpenCodeAnonymous, OpenCodeEndpoint: model.OpenCodeFreeEndpoint, OpenCodeTransport: model.OpenCodeNativeReadAsk,
		StartedAt: now.Add(-time.Second), FinishedAt: &now, EffectiveScope: &scope, OpenCodeCatalogSHA256: cost.VerifiedRoute.OpenCodeCatalogSHA256, Cost: cost,
		OpenCode: &model.OpenCodeRunEvidence{GuardVerified: true, PromptSent: true, TerminalVerified: true, Model: historical, ReportedCost: &zero, Cost: cost}}
	if !orchestration.OpenCodeVerifiedSuccess(attempt) {
		t.Fatal("invalid test receipt")
	}
	untrusted := attempt
	untrusted.Model = "opencode/private.host"
	j := model.Job{ID: "past", RepoID: "demo", RequestID: "past", PolicyDigest: cfg.Repositories["demo"].PolicyDigest(), CreatedAt: now, Status: model.Completed, Attempts: []model.Attempt{attempt, untrusted}}
	if _, err := db.Insert([]model.Job{j}, "past"); err != nil {
		t.Fatal(err)
	}
	diagnostics, err := store.RecentJobDiagnostics(t.Context(), cfg, "demo", orchestration.HistoricalModelIdentity)
	if err != nil || len(diagnostics) != 1 || len(diagnostics[0].ExecutionAttempts) != 2 {
		t.Fatalf("read operator diagnostics: %v", err)
	}
	if attempts := diagnostics[0].ExecutionAttempts; attempts[0].Model != historical || attempts[1].Model != "" {
		t.Errorf("operator diagnostics exposed models %q, %q", attempts[0].Model, attempts[1].Model)
	}
	var calls atomic.Int32
	reg := providers.Registry{RefreshOpenCode: func(context.Context) ([]model.Capability, error) {
		if calls.Add(1) == 1 {
			return []model.Capability{cap}, nil
		}
		return nil, nil
	}}
	e, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, reg)
	read := func(repo string) map[string]any {
		t.Helper()
		out := callServerTool(t.Context(), t, session, "list_capabilities", map[string]any{"repo_id": repo, "provider": "opencode"})
		rows := out["providers"].([]any)
		if len(rows) != 1 {
			t.Errorf("wanted one current catalog row, got %d", len(rows))
			return nil
		}
		return rows[0].(map[string]any)
	}
	submit := func(id string) {
		t.Helper()
		_ = callServerTool(t.Context(), t, session, "delegate_task", map[string]any{"repo_id": "demo", "request_id": id, "objective": "inspect fixture", "execution_mode": "async", "routing_profile": "price"})
	}
	if read("demo")["reason"] != "OPENCODE_CATALOG_UNVERIFIED" {
		t.Error("missing unobserved state")
	}
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var schema []byte
	for _, tool := range tools.Tools {
		if tool.Name == "list_capabilities" {
			schema, _ = json.Marshal(tool.InputSchema)
		}
	}
	if !strings.Contains(string(schema), `"refresh_catalog"`) {
		t.Error("missing opt-in capability schema")
	}
	for _, args := range []map[string]any{{"provider": "opencode"}, {"repo_id": "demo", "provider": "claude"}, {"repo_id": "other", "provider": "opencode"}, {"repo_id": "unknown", "provider": "opencode"}} {
		args["refresh_catalog"] = true
		out := callServerTool(t.Context(), t, session, "list_capabilities", args)
		if out["code"] == nil || calls.Load() != 0 {
			t.Error("out-of-scope refresh admitted")
		}
	}
	_ = callServerTool(t.Context(), t, session, "list_capabilities", map[string]any{"repo_id": "demo", "provider": "opencode", "refresh_catalog": true})
	_, jobs, err := store.ReadEvidence(t.Context(), cfg.StateDir)
	if err != nil || len(jobs) != 1 || jobs[0].ID != "past" {
		t.Fatal("metadata refresh changed job state")
	}
	if calls.Load() != 1 {
		t.Error("explicit refresh did not obtain first catalog")
	}
	if row := read("demo"); row["model"] != cap.Model || row["status"] != "available" {
		t.Errorf("authoritative refresh not listed: %v", row)
	}
	if row := read("other"); row["status"] != "disabled" {
		t.Error("repo filter lost")
	}
	submit("second")
	if row := read("demo"); row["model"] == cap.Model || row["status"] == "available" {
		t.Error("removed model advertised")
	}
	audit := callServerTool(t.Context(), t, session, "get_routing_audit", map[string]any{"repo_id": "demo", "job_id": "past"})
	attempts := audit["execution_attempts"].([]any)
	if attempts[0].(map[string]any)["model"] != historical || attempts[1].(map[string]any)["model"] != nil {
		t.Error("missing verified historic identity or untrusted identity exposed")
	}
	busy := connectRoutingServer(t, nil, cfg, reg)
	caps := callServerTool(t.Context(), t, busy, "list_capabilities", map[string]any{"repo_id": "demo"})
	if caps["scheduler_status"] != "state_busy" || caps["providers"] != nil {
		t.Fatal("busy session exposed an inventory")
	}
}

func TestRefreshedOpenCodePickerListsCurrentFreeModelsWithoutCodexBar(t *testing.T) {
	cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{
		"demo": {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"opencode"}},
	}}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	candidate := func(id string) model.Capability {
		return model.Capability{
			Provider: "opencode", Model: id, Mode: "tool_free", Status: "available", Speed: "fast",
			Fingerprint: model.Hash([]byte("fixture binary")), AttestedAccount: model.OpenCodeAnonymous,
			OpenCodeAccount: model.OpenCodeAnonymous, OpenCodeTransport: model.OpenCodeNativeReadAsk,
			OpenCodeEndpoint: model.OpenCodeFreeEndpoint, OpenCodeCatalogSHA256: model.Hash([]byte(id)),
			Quality: []model.QualityEvidence{{Role: "inference", Tier: 1, Source: "SCOPED_ROUTE_PREFLIGHT"}},
			Cost: &model.CostEvidence{Policy: "FREE_ONLY", Status: "ZERO_PRICE_CATALOG", Documented: "VERIFIED",
				RuntimeVerified: "UNKNOWN", Account: model.OpenCodeAnonymous},
		}
	}
	var calls atomic.Int32
	reg := providers.Registry{RefreshOpenCode: func(context.Context) ([]model.Capability, error) {
		if calls.Add(1) == 1 {
			return []model.Capability{candidate("opencode/current.alpha"), candidate("opencode/current.beta"), candidate("opencode/current.gamma")}, nil
		}
		return []model.Capability{candidate("opencode/current.beta"), candidate("opencode/current.delta"), candidate("opencode/current.gamma")}, nil
	}}
	e, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, reg)
	for _, want := range [][]string{
		{"opencode/current.alpha", "opencode/current.beta", "opencode/current.gamma"},
		{"opencode/current.beta", "opencode/current.delta", "opencode/current.gamma"},
	} {
		out := callServerTool(t.Context(), t, session, "list_capabilities", map[string]any{
			"repo_id": "demo", "provider": "opencode", "refresh_catalog": true, "include_quota": true,
		})
		var listed, quotaModels []string
		for _, raw := range out["providers"].([]any) {
			row := raw.(map[string]any)
			id, _ := row["model"].(string)
			if row["provider"] != "opencode" || row["status"] != "available" || row["opencode_catalog_sha256"] != model.Hash([]byte(id)) {
				t.Errorf("expected an available verified catalog row, got %v", row)
			}
			listed = append(listed, id)
		}
		for _, raw := range out["quota"].([]any) {
			row := raw.(map[string]any)
			id, _ := row["model"].(string)
			if row["provider"] != "opencode" || row["state"] != "UNKNOWN" || row["remaining"] != nil {
				t.Errorf("expected an unknown OpenCode balance, got %v", row)
			}
			quotaModels = append(quotaModels, id)
		}
		slices.Sort(listed)
		slices.Sort(quotaModels)
		if !slices.Equal(listed, want) || !slices.Equal(quotaModels, want) {
			t.Fatalf("picker models %v and quota models %v, want %v in both", listed, quotaModels, want)
		}
		summary := out["routing_summary"].(map[string]any)
		recommended, _ := summary["recommended_free"].(string)
		if id, ok := strings.CutPrefix(recommended, "opencode:"); !ok || !slices.Contains(want, id) {
			t.Fatalf("expected a current free recommendation, got %v with routes %v", summary, out["routing_preview"])
		}
	}
}

func TestExplicitCatalogRefreshCancellation(t *testing.T) {
	cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{
		"demo": {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"opencode"}},
	}}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	started, stopped := make(chan struct{}), make(chan struct{})
	reg := providers.Registry{RefreshOpenCode: func(ctx context.Context) ([]model.Capability, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	}}
	e, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, reg)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{Name: "list_capabilities", Arguments: map[string]any{"repo_id": "demo", "provider": "opencode", "refresh_catalog": true}})
	}()
	for _, signal := range []chan struct{}{started, stopped, done} {
		select {
		case <-signal:
		case <-time.After(5 * time.Second):
			t.Fatal("metadata refresh did not start and cancel cleanly")
		}
		cancel()
	}
}
