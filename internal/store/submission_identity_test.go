// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/orchestration"
	"github.com/faoztas/ahenk-mcp/internal/providers"
	"github.com/faoztas/ahenk-mcp/internal/store"
	"modernc.org/sqlite"
)

func identityConfig(t *testing.T) model.Config {
	return model.Config{StateDir: filepath.Join(t.TempDir(), "state"), Repositories: map[string]model.Repo{"repo": {Root: t.TempDir(), AllowedPaths: []string{"."}, Providers: []string{"codex", "agy"}}}}
}

func identityEngine(t *testing.T, cfg model.Config) (*orchestration.Engine, *store.Store) {
	t.Helper()
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	e, err := orchestration.New(cfg, db, providers.Registry{})
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	return e, db
}

func intent(t *testing.T) model.Submission {
	t.Helper()
	in := model.DelegateTaskInput{Objective: "Inspect ordering", RequestID: "request", RepoID: "repo"}
	sub, _, _, err := in.Normalize("", nil)
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func routedSubmit(e *orchestration.Engine, sub model.Submission) (model.Job, error) {
	return e.SubmitRouted(sub, &model.InitialRoute{Provider: "agy", Model: "gemini", SelectedModel: "agy/gemini", ResolvedEffort: "medium", AutoRouted: true})
}

func TestSubmissionIdentityReadsLegacyAndRestarts(t *testing.T) {
	for _, kind := range []string{"legacy auto", "legacy AGY", "missing evidence", "wrong evidence", "exact legacy", "v2"} {
		run := func(t *testing.T) {
			cfg := identityConfig(t)
			cfg.Repositories["other"] = model.Repo{Root: t.TempDir(), AllowedPaths: []string{"."}}
			sub := intent(t)
			e, db := identityEngine(t, cfg)
			old := sub
			old.ObjectiveOnly = false // Pre-provenance digest.
			old.PreferredProvider = "codex"
			old.PreferredModel = "gpt"
			old.TargetEffort = "high"
			if kind == "legacy AGY" {
				old.PreferredProvider = "agy"
				old.PreferredModel = "gemini-3.8-flash"
			}
			if fault := old.Task.Validate(cfg.Repositories["repo"]); fault != nil {
				t.Fatal(fault)
			}
			id := "original"
			if kind == "v2" {
				j, err := routedSubmit(e, sub)
				if err != nil {
					t.Fatal(err)
				}
				id = j.ID
			} else {
				// Keep the completed legacy job within the retention window across restart.
				j := model.Job{ID: id, CreatedAt: time.Now().UTC(), RepoID: sub.RepoID, RequestID: sub.RequestID, Task: old.Task, PolicyDigest: model.Digest(cfg.Repositories["repo"]), Status: model.Completed}
				if _, err := db.Insert([]model.Job{j}, model.Digest(old)); err != nil {
					t.Fatal(err)
				}
				if kind == "legacy auto" || kind == "legacy AGY" || kind == "wrong evidence" {
					m := "codex/gpt"
					if kind == "legacy AGY" {
						m = "antigravity/" + old.PreferredModel
					}
					if kind == "wrong evidence" {
						m = "codex/other"
					}
					if err := db.RecordRoutingAudit(store.JobRoutingAudit{JobID: id, AttemptNumber: 1, AssignedModel: m, AssignedEffort: "high", DispatchStatus: "SUCCESS", TaskCategory: "coding", RouteReason: "NOMINAL_HIGH_EFFORT"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			e.Close()
			db.Close()
			e, db = identityEngine(t, cfg)
			defer db.Close()
			defer e.Close()
			// Advance the restarted engine through its first retention sweep.
			synctest.Wait()
			time.Sleep(time.Second)
			synctest.Wait()
			if kind == "exact legacy" {
				sub = old
			}
			j, err := e.Submit(sub)
			if kind == "missing evidence" || kind == "wrong evidence" {
				var fault *model.Fault
				if !errors.As(err, &fault) || fault.Code != "IDEMPOTENCY_CONFLICT" {
					t.Fatalf("unproven match: %v", err)
				}
				return
			}
			if err != nil || j.ID != id {
				t.Fatalf("retry after restart: %s %v", j.ID, err)
			}
			switch kind {
			case "v2":
				if j.InitialRoute == nil || j.InitialRoute.SelectedModel != "agy/gemini" || j.Task.PreferredProvider != "" || j.Task.PreferredModel != "" || j.Task.TargetEffort != "" {
					t.Fatalf("restart lost intent or first decision: %+v", j)
				}
			case "legacy AGY":
				if j.InitialRoute == nil || j.InitialRoute.SelectedModel != "antigravity/gemini-3.8-flash" || j.InitialRoute.Provider != "agy" || len(j.Attempts) != 0 {
					t.Fatal("lost historical AGY route or started another attempt")
				}
			case "legacy auto":
				if j.InitialRoute == nil || j.InitialRoute.SelectedModel != "codex/gpt" {
					t.Fatal("legacy decision lost")
				}
				var conflict *model.Fault
				if _, err := e.Submit(old); !errors.As(err, &conflict) || conflict.Code != "IDEMPOTENCY_CONFLICT" {
					t.Fatalf("explicit target matching a legacy automatic route: got %v, want IDEMPOTENCY_CONFLICT", err)
				}
			}
			other := sub
			other.RepoID = "other"
			separate, err := e.Submit(other)
			if err != nil || separate.ID == id {
				t.Fatalf("request crossed repo boundary: %s %v", separate.ID, err)
			}
			sub.Objective += " changed"
			if _, err := e.Submit(sub); err == nil {
				t.Fatal("changed intent admitted")
			}
		}
		t.Run(kind, func(t *testing.T) { synctest.Test(t, run) })
	}
}

func TestSubmissionIdentityRollsBackOnAuditWriteFailure(t *testing.T) {
	cfg := identityConfig(t)
	e, db := identityEngine(t, cfg)
	defer db.Close()
	defer e.Close()
	raw, err := sql.Open("sqlite", filepath.Join(cfg.StateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_, err = raw.Exec("CREATE TRIGGER reject_audit BEFORE INSERT ON job_routing_audit BEGIN SELECT RAISE(ABORT, 'injected audit failure'); END")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = routedSubmit(e, intent(t)); err == nil {
		t.Fatal("missing audit error")
	}
	assertNoSubmissionRows(t, raw)
}

func assertNoSubmissionRows(t *testing.T, raw *sql.DB) {
	t.Helper()
	for _, table := range []string{"jobs", "audit", "job_routing_audit"} {
		var count int
		if err := raw.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s has %d rows after failed submission", table, count)
		}
	}
}

func TestSubmissionContextWaitingForConnection(t *testing.T) {
	for _, route := range []string{"single", "explicit", "auto", "batch", "batch deadline"} {
		t.Run(route, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, db := identityEngine(t, identityConfig(t))
				defer db.Close()
				defer e.Close()
				synctest.Wait()
				raw := db.DBForTest()
				conn, err := raw.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				before := raw.Stats().WaitCount
				sub := intent(t)
				var ctx context.Context
				var cancel context.CancelFunc
				wantErr := context.Canceled
				if route == "batch deadline" {
					ctx, cancel = context.WithTimeout(t.Context(), time.Nanosecond)
					wantErr = context.DeadlineExceeded
				} else {
					ctx, cancel = context.WithCancel(t.Context())
				}
				defer cancel()
				result := make(chan error, 1)
				go func() {
					var err error
					switch route {
					case "single":
						_, err = e.SubmitRoutedContext(ctx, sub, nil)
					case "explicit":
						_, err = e.SubmitRoutedContext(ctx, sub, &model.InitialRoute{SelectedModel: "codex/example"})
					case "auto":
						_, _, err = e.SubmitAutoRoutedContext(ctx, sub, "", nil)
					case "batch", "batch deadline":
						_, err = e.SubmitBatchContext(ctx, model.Batch{RequestID: sub.RequestID, RepoID: sub.RepoID, Items: []model.Item{{Key: "child", Task: sub.Task}}}, nil)
					}
					result <- err
				}()
				synctest.Wait()
				if raw.Stats().WaitCount != before+1 {
					t.Fatal("submission did not reach the SQLite connection queue")
				}
				if route == "batch deadline" {
					time.Sleep(time.Nanosecond)
				} else {
					cancel()
				}
				synctest.Wait()
				select {
				case err := <-result:
					if !errors.Is(err, wantErr) {
						t.Errorf("submission returned %v", err)
					}
				default:
					conn.Close()
					t.Errorf("submission waited for connection release and returned %v", <-result)
				}
				conn.Close()
				assertNoSubmissionRows(t, raw)
			})
		})
	}
}

func TestCancellationDuringRoutingAuditRollsBackSubmission(t *testing.T) {
	e, db := identityEngine(t, identityConfig(t))
	defer db.Close()
	defer e.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	raw := db.DBForTest()
	conn, err := raw.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// At this point in insertion SQLite has already written the job (including
	// its request identity) and its lifecycle audit within the transaction.
	err = conn.Raw(func(driverConn any) error {
		driverConn.(sqlite.HookRegisterer).RegisterPreUpdateHook(func(change sqlite.SQLitePreUpdateData) {
			if change.TableName == "job_routing_audit" {
				cancel()
			}
		})
		return nil
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	sub := intent(t)
	job, err := e.SubmitRoutedContext(ctx, sub, &model.InitialRoute{SelectedModel: "codex/example"})
	if job.ID != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled during routing audit: job %q, error %v", job.ID, err)
	}
	assertNoSubmissionRows(t, raw)
	if _, err := e.Submit(sub); err != nil {
		t.Fatalf("reuse rolled-back request identity: %v", err)
	}
}
