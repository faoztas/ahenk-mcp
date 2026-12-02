// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

func TestDiscoveryReportsConnectionOnUnknownRepoAndJob(t *testing.T) {
	session, _, _, _ := setupTestServer(t)
	for _, tc := range []struct {
		tool string
		args map[string]any
		code string
	}{
		{"list_capabilities", map[string]any{"repo_id": "unknown"}, "REPO_NOT_REGISTERED"},
		{"get_job_result", map[string]any{"job_id": "unknown"}, "NOT_FOUND"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			got := callServerTool(t.Context(), t, session, tc.tool, tc.args)
			hash, _ := got["binary_sha256"].(string)
			if got["code"] != tc.code || got["scheduler_status"] != "active" || got["version"] != model.Version || !model.ValidSHA256(hash) {
				t.Errorf("missing safe connection identity: %v", got)
			}
			if got["providers"] != nil || got["repo_admission"] != nil {
				t.Errorf("unknown scope has an inventory: %v", got)
			}
		})
	}
}

func TestDiscoverySuggestedCatalogRefreshUsesRegisteredCWD(t *testing.T) {
	repo := t.TempDir()
	if output, err := exec.Command("git", "init", "--quiet", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, output)
	}
	subdir := filepath.Join(repo, "docs")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{
		"demo":  {Root: repo, AllowedPaths: []string{"docs"}, Providers: []string{"opencode"}},
		"other": {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"codex"}},
	}}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var probes atomic.Int32
	reg := providers.Registry{RefreshOpenCode: func(context.Context) ([]model.Capability, error) {
		probes.Add(1)
		return nil, errors.New("test catalog unreachable")
	}}
	e, err := orchestration.New(cfg, db, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session := connectRoutingServer(t, e, cfg, reg)
	call := func(args map[string]any) map[string]any {
		t.Helper()
		return callServerTool(t.Context(), t, session, "list_capabilities", args)
	}

	if got := call(map[string]any{"provider": "opencode"}); got["next_action"] != "supply_repo_scope_for_catalog_refresh" || got["next_args"] != nil {
		t.Errorf("expected guidance to establish scope: %v", got)
	}
	if got := call(map[string]any{"repo_id": "other", "provider": "opencode"}); got["next_action"] != nil || got["next_args"] != nil {
		t.Errorf("catalog refresh suggested for disallowed repo: %v", got)
	}
	if got := call(map[string]any{"cwd": subdir, "provider": "opencode", "include_quota": true}); got["repo_id"] != "demo" || got["next_action"] != "refresh_opencode_catalog" {
		t.Errorf("cwd discovery did not give the scoped catalog next action: %v", got)
	} else if next, _ := got["next_args"].(map[string]any); len(next) != 4 ||
		next["repo_id"] != "demo" || next["provider"] != "opencode" || next["refresh_catalog"] != true || next["include_quota"] != true {
		t.Errorf("incorrect scoped refresh arguments: %v", next)
	}
	if probes.Load() != 0 {
		t.Fatal("discovery unexpectedly performed a catalog probe")
	}
	got := call(map[string]any{"cwd": subdir, "provider": "opencode", "refresh_catalog": true})
	if probes.Load() != 1 || got["repo_id"] != "demo" || got["next_action"] != "check_opencode_catalog_access" || got["next_args"] != nil {
		t.Errorf("failed refresh offered a retry instead of a catalog diagnosis: %v", got)
	}
}
