// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package mcpserver

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
)

func TestCLIRepositoryDisclosure(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "src/value.txt"), []byte("scoped-fixture-marker"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"init"}, {"add", "src/value.txt"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "fixture"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = root
				cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("fixture git: %s %v", out, err)
				}
			}
			bin := filepath.Join(t.TempDir(), provider)
			script := `#!/bin/sh
case "$1" in --fixture-ready) exit 0 ;; -c) exit 1 ;; esac
input=$(cat)
case "$input" in
 *reject-output*) answer=sk-abcdefghijklmnopFAKE ;;
 *scoped-fixture-marker*) answer=scoped-result ;;
 *src*) answer=path-disclosed ;;
 *) answer=objective-result ;;
esac
`
			modelID := "gpt-6.1-sol"
			if provider == "claude" {
				modelID = "claude-sonnet-5-5"
				script += `printf '{"subtype":"success","result":"%s","session_id":"fixture"}\n' "$answer"`
			} else {
				script += `echo '{"type":"thread.started","thread_id":"fixture"}'
printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$answer"
echo '{"type":"turn.completed"}'`
			}
			if err = os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := exec.Command(bin, "--fixture-ready").Run(); err != nil {
				t.Fatal(err)
			}
			cfg := model.Config{Repositories: map[string]model.Repo{"registered": {Root: root, AllowedPaths: []string{"src"}, Providers: []string{provider}}}, StateDir: filepath.Join(t.TempDir(), "state"), Providers: []model.ProviderConfig{{ID: provider, Model: modelID, Path: bin}}}
			reg := providers.New(cfg)
			db, err := store.Open(cfg.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			e, err := orchestration.New(cfg, db, reg)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			session := connectRoutingServer(t, e, cfg, reg)
			stored, err := sql.Open("sqlite", filepath.Join(db.Dir, "state.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer stored.Close()
			var legacyID string
			var historical model.Job
			for _, tc := range []struct {
				name string
				task any
				want string
			}{
				{"legacy", "ordinary objective", "objective-result"},
				{"structured", map[string]any{"objective": "ordinary objective", "mode": "read_only", "allowed_paths": []string{"src/value.txt"}}, "objective-result"},
				{"implicit-scope", map[string]any{"objective": "ordinary objective", "mode": "read_only", "data_class": "synthetic"}, "objective-result"},
				{"classified", map[string]any{"objective": "ordinary objective", "mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"src/value.txt"}}, "scoped-result"},
				{"invalid", map[string]any{"objective": "reject-output", "mode": "read_only", "data_class": "synthetic", "allowed_paths": []string{"src/value.txt"}}, ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					args := map[string]any{"cwd": root, "task": tc.task, "request_id": tc.name, "execution_mode": "async", "target": map[string]string{"provider": provider, "model": modelID}}
					submitted, err := callMCPTool(session, "delegate_task", args)
					if err != nil {
						t.Fatal(err)
					}
					id, _ := submitted["job_id"].(string)
					if tc.name == "legacy" {
						legacyID = id
					}
					j, err := e.Wait(t.Context(), id, 30*time.Second)
					if err != nil {
						t.Fatal(err)
					}
					if tc.name == "classified" {
						historical = model.Job{ID: "prior-format", RequestID: "prior-format", RepoID: j.RepoID, PolicyDigest: j.PolicyDigest, Task: j.Task, SnapshotID: j.SnapshotID, Status: model.Paused, CreatedAt: j.CreatedAt, DeadlineAt: j.DeadlineAt}
					}
					if tc.want == "" {
						if j.Reason != "INVALID_OUTPUT" || j.Result != nil {
							t.Fatalf("invalid response state %s/%s", j.Status, j.Reason)
						}
					} else if j.Status != model.Completed || j.Result == nil || j.Result.Summary != tc.want {
						t.Errorf("unexpected result for %s: %s/%s %+v", tc.name, j.Status, j.Reason, j.Result)
					}
					var attempts string
					if err := stored.QueryRow("SELECT json_extract(body, '$.attempts') FROM jobs WHERE id=?", id).Scan(&attempts); err != nil {
						t.Fatal(err)
					}
					if strings.Contains(attempts, `"summary":`) || !strings.Contains(attempts, `"terminal_verified":true`) {
						t.Error("unexpected persisted CLI evidence")
					}
					route, err := callMCPTool(session, "get_job_result", map[string]any{"view": "route", "job_id": id})
					if err != nil {
						t.Fatal(err)
					}
					raw, err := json.Marshal(route["attempts"])
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(raw), `"summary":`) || !strings.Contains(string(raw), `"terminal_verified":true`) {
						t.Error("route exposed worker output")
					}
				})
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			if historical.SnapshotID == "" {
				t.Fatal("missing classified snapshot")
			}
			if _, err := db.Insert([]model.Job{historical}, "historical"); err != nil {
				t.Fatal(err)
			}
			restarted, err := orchestration.New(cfg, db, reg)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			again := connectRoutingServer(t, restarted, cfg, reg)
			retry := map[string]any{"cwd": root, "task": "ordinary objective", "request_id": "legacy", "execution_mode": "async", "target": map[string]string{"provider": provider, "model": modelID}}
			replayed, err := callMCPTool(again, "delegate_task", retry)
			if err != nil || replayed["job_id"] != legacyID {
				t.Fatal("objective-only replay lost its identity", err)
			}
			retry["data_class"] = "synthetic"
			retry["allowed_paths"] = []string{"src"}
			changed, err := callMCPTool(again, "delegate_task", retry)
			if err != nil || changed["code"] != "IDEMPOTENCY_CONFLICT" || changed["job_id"] != nil {
				t.Fatal("request ID replay changed its repository authorization", err)
			}
			if _, err := restarted.Resume(historical.ID, "resume"); err != nil {
				t.Fatal(err)
			}
			resumed, err := restarted.Wait(t.Context(), historical.ID, 30*time.Second)
			if err != nil || resumed.Status != model.Completed || resumed.Result == nil || resumed.Result.Summary != "objective-result" || resumed.SnapshotID != "" {
				t.Fatal("historical row disclosed an unclassified snapshot", err, resumed.Status)
			}
		})
	}
}

func TestHistoricalCLIProjectionOmitsSummary(t *testing.T) {
	raw, err := publicAttempt.project([]byte(`{"codex":{"summary":"old","terminal_verified":true},"claude":{"summary":"old","terminal_verified":true}}`))
	if err != nil || strings.Contains(string(raw), "old") || strings.Count(string(raw), "terminal_verified") != 2 {
		t.Fatal("historical CLI projection failed")
	}
}

func TestReopenedHistoricalPrivatePatch(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	repoDir := filepath.Join(root, "repo")
	for _, dir := range []string{state, repoDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	old := model.Submission{RepoID: "registered", RequestID: "old-patch", Task: model.Task{
		Objective: "Update value", Mode: "patch", AllowedPaths: []string{"value.go"}, DataClass: model.PrivateSourceData,
		ExecutionProfile: "implementation", MaxDepth: 1, PreferredProvider: "fixture-a",
		Acceptance: []model.Check{{ID: "value", Description: "Verify value", CheckID: "verify"}},
	}}
	repo := model.Repo{Root: repoDir, AllowedPaths: old.AllowedPaths, Providers: []string{"fixture-a"},
		Limits: model.ProjectLimits{RequireIndependentReview: true},
		PrivateSource: &model.PrivateSourcePolicy{ExpiresAt: time.Now().UTC().Add(time.Hour), Files: map[string]string{"value.go": model.Hash([]byte("package value"))},
			Briefs: []string{model.PrivateBriefDigest(old.Objective, old.Acceptance)}, AllowWrite: true, WriterIsolationVerified: true, RequireIndependentReview: true, GoChecks: map[string]string{"verify": "TestValue"},
			Routes: []model.PrivateRoute{{Provider: "fixture-a", Model: "synthetic", Fingerprint: model.Hash([]byte("fixture")), DataHandlingReviewed: true}}}}
	cfg := model.Config{EnableFixture: true, StateDir: state, Repositories: map[string]model.Repo{old.RepoID: repo}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = model.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if fault := old.Task.Validate(cfg.Repositories[old.RepoID]); fault != nil {
		t.Fatal(fault)
	}
	db, err := store.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	j := model.Job{RepoID: old.RepoID, RequestID: old.RequestID, ID: "historical-patch", Task: old.Task, CreatedAt: now, DeadlineAt: now.Add(time.Minute), Status: model.Completed, PolicyDigest: repo.PolicyDigest()}
	// Historical v2 hashed the validated request before routing, with no disclosure bit.
	// This fixture has no explicit complexity, so its optional presence flag was absent.
	type historicalInput struct {
		RequestID string `json:"request_id"`
		RepoID    string `json:"repo_id"`
		model.Task
	}
	wire := historicalInput{old.RequestID, old.RepoID, old.Task}
	if _, err := db.Insert([]model.Job{j}, "v2:"+model.Digest(wire)); err != nil {
		t.Fatal(err)
	}
	legacy := j
	legacy.ID, legacy.RequestID = "pre-v2", "pre-v2-patch"
	wire.RequestID = legacy.RequestID
	if _, err := db.Insert([]model.Job{legacy}, model.Digest(wire)); err != nil {
		t.Fatal(err)
	}
	damaged := j
	damaged.ID, damaged.RequestID = "damaged", "damaged-patch"
	wire.RequestID = damaged.RequestID
	damaged.Task.AllowedPaths = []string{"different.go"}
	if _, err := db.Insert([]model.Job{damaged}, "v2:"+model.Digest(wire)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, name := range []string{"damaged", "inferred-class", "inferred-path", "pre-v2", "conflict", "new", "revoked", "changed-acl", "expired"} {
		t.Run(name, func(t *testing.T) {
			r := repo
			grant := *r.PrivateSource
			r.PrivateSource = &grant
			if name == "revoked" {
				approved := false
				grant.OwnerConsent = &approved
			}
			if name == "changed-acl" {
				r.AllowedPaths = []string{"other.go"}
			}
			if name == "expired" {
				grant.ExpiresAt = now.Add(-time.Minute)
			}
			cfg.Repositories[old.RepoID] = r
			db, err := store.Open(state)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			e, err := orchestration.New(cfg, db, providers.Registry{})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			session := connectRoutingServer(t, e, cfg, providers.Registry{})
			args := map[string]any{"repo_id": old.RepoID, "request_id": old.RequestID, "objective": old.Objective, "mode": "patch", "execution_mode": "async", "execution_profile": old.ExecutionProfile, "preferred_provider": old.PreferredProvider, "acceptance": old.Acceptance}
			if name == "inferred-class" {
				args["allowed_paths"] = old.AllowedPaths
			} else {
				args["data_class"] = old.DataClass
			}
			want := ""
			wantID := j.ID
			switch name {
			case "damaged":
				args["request_id"] = damaged.RequestID
				want = "IDEMPOTENCY_CONFLICT"
			case "pre-v2":
				args["request_id"] = legacy.RequestID
				wantID = legacy.ID
			case "new":
				args["request_id"] = "new"
				want = "POLICY_DENIED"
			case "conflict":
				args["priority"] = "high"
				want = "IDEMPOTENCY_CONFLICT"
			case "revoked", "changed-acl", "expired":
				want = "NOT_FOUND"
			}
			out, err := callMCPTool(session, "delegate_task", args)
			if err != nil {
				t.Fatal(err)
			}
			if want == "" && out["job_id"] != wantID || want != "" && (out["code"] != want || out["job_id"] != nil) {
				t.Fatalf("replay response %v", out)
			}
			rows, err := db.All()
			if err != nil || len(rows) != 3 || len(rows[0].Attempts) != 0 || len(rows[1].Attempts) != 0 || len(rows[2].Attempts) != 0 {
				t.Fatal("unexpected admissions", err)
			}
		})
	}
}

func TestCLIViewRequiresSessionDigest(t *testing.T) {
	digest := model.Hash([]byte("synthetic-session"))
	for _, id := range []string{"legacy-session", digest} {
		data, err := json.Marshal(publicView{model.Attempt{
			Codex: &model.CLIRunEvidence{SessionSHA256: id}, Claude: &model.CLIRunEvidence{SessionSHA256: id},
		}, publicAttempt})
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Codex, Claude map[string]string }
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		for provider, cli := range map[string]map[string]string{"codex": got.Codex, "claude": got.Claude} {
			val, ok := cli["session_sha256"]
			if ok != (id == digest) || ok && val != digest {
				t.Errorf("%s accepted wrong session evidence", provider)
			}
		}
	}
}
