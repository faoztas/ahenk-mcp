// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
	"github.com/faoztas/ahenk-mcp/internal/providers"
)

// The script invokes this test binary in place of the two vendor CLIs.
// The marker is recovered only from worker stdin, including on the read-only leg.
func TestScopedCLIWorker(t *testing.T) {
	pos := slices.Index(os.Args, "--")
	if pos < 0 {
		return
	}
	args := os.Args[pos+1:]
	if len(args) != 3 {
		t.Fatal("invalid fixture invocation")
	}
	provider, role, value := args[0], args[1], args[2]
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Objective  string            `json:"objective"`
		Acceptance []model.Check     `json:"acceptance"`
		Files      map[string]string `json:"files"`
		Handoffs   []model.Handoff   `json:"verified_handoffs"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.Acceptance) != 1 || in.Files["value.txt"] == "" || bytes.Contains(raw, []byte("excluded-private")) {
		t.Fatal("invalid worker input")
	}
	if _, err := os.Stat("private.txt"); !os.IsNotExist(err) {
		t.Fatal("excluded file accessible in worker cwd")
	}
	marker := strings.TrimSpace(in.Files["value.txt"])
	answer := marker
	if in.Objective == "Report the snapshot value" {
		if _, err := os.Stat("value.txt"); !os.IsNotExist(err) {
			t.Fatal("read-only CLI given a source checkout")
		}
	} else if role == "write" {
		attemptDir := filepath.Join("..", "..")
		lease := os.NewFile(3, "worker lease")
		held, err := lease.Stat()
		want, statErr := os.Stat(filepath.Join(attemptDir, ".worker.lock"))
		if err != nil || statErr != nil || !os.SameFile(held, want) || execution.LeaseReleased(attemptDir) {
			t.Fatal("implementation worker did not inherit its attempt lease")
		}
		if err := os.WriteFile("value.txt", []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	} else if role == "review" {
		if len(in.Handoffs) != 1 {
			t.Fatal("missing handoff")
		}
		h := in.Handoffs[0]
		if h.Review == nil || h.Manifest.SHA256 != model.Hash([]byte(h.Content)) ||
			len(h.Review.Acceptance) != 1 || h.Review.Acceptance[0].Description != "Value becomes correct" ||
			!strings.Contains(h.Content, "-"+marker+"\n") || !slices.Equal(h.Review.ChangedPaths, []string{"value.txt"}) {
			t.Fatal("unbound review input")
		}
		answer = `{"verdict":"APPROVED","findings":[]}`
		if !strings.Contains(h.Content, "\n+correct\n") {
			answer = `{"verdict":"CHANGES_REQUESTED","findings":[{"severity":"high","path":"value.txt","message":"Replacement violates expected value."}]}`
		}
		if value == "malformed" {
			answer = "invalid review"
		}
	}
	encoder := json.NewEncoder(os.Stdout)
	if provider == "claude" {
		err = encoder.Encode(map[string]any{"session_id": "fixture", "subtype": "success", "result": answer, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	} else {
		fmt.Println(`{"type":"thread.started","thread_id":"fixture"}`)
		err = encoder.Encode(map[string]any{"type": "item.completed", "item": map[string]string{"type": "agent_message", "text": answer}})
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`)
	}
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestCLIReviewerBindsHandoff(t *testing.T) {
	for _, tc := range []struct{ writer, reviewer, value string }{
		{"codex", "claude", "correct"}, {"claude", "codex", "faulty"},
		{"claude", "codex", "changed-after-dispatch"},
		{"codex", "claude", "malformed"}, {"claude", "codex", "malformed"},
	} {
		t.Run(tc.writer+"-to-"+tc.reviewer+"-"+tc.value, func(t *testing.T) {
			e, dir := setupTestEngine(t)
			root, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			marker := "marker-" + rand.Text()
			for name, body := range map[string]string{"value.txt": marker + "\n", "private.txt": "excluded-private\x00" + rand.Text()} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			setupTestGitRepo(t, root)
			// An accidental worktree read of the excluded tracked file now fails.
			if err := os.Chmod(filepath.Join(root, "private.txt"), 0000); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cfg := model.Config{}
			for _, provider := range []string{tc.writer, tc.reviewer} {
				role := "review"
				if provider == tc.writer {
					role = "write"
				}
				bin := filepath.Join(canonicalTempDir(t), provider)
				value := tc.value
				if value == "changed-after-dispatch" {
					value = "correct"
				}
				script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = -c ] && exit 1\nexec '%s' -test.run='^TestScopedCLIWorker$' -- %s %s %s\n", strings.ReplaceAll(exe, "'", "'\\''"), provider, role, value)
				if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				modelID := "gpt-6.1-sol"
				if provider == "claude" {
					modelID = "claude-sonnet-5-5"
				}
				cfg.Providers = append(cfg.Providers, model.ProviderConfig{ID: provider, Model: modelID, Path: bin})
			}
			reg := providers.New(cfg)
			reg.Candidates = slices.DeleteFunc(reg.Candidates, func(c model.Capability) bool {
				return !slices.ContainsFunc(cfg.Providers, func(p model.ProviderConfig) bool { return p.ID == c.Provider && p.Model == c.Model })
			})
			e.mu.Lock()
			repo := e.cfg.Repositories["test-repo"]
			repo.Root = root
			repo.AllowedPaths = []string{"value.txt"}
			repo.Providers = []string{tc.writer, tc.reviewer}
			e.cfg.Repositories["test-repo"] = repo
			e.reg = reg
			if tc.value == "changed-after-dispatch" {
				e.runReadOnly = func(reg providers.Registry, ctx context.Context, dir string, c model.Capability, task model.Task, files map[string]string, handoffs []model.Handoff) (execution.FixtureInput, error) {
					out, err := reg.Run(ctx, dir, c, task, files, handoffs)
					if err == nil && len(handoffs) == 1 {
						err = os.WriteFile(filepath.Join(e.artifacts, handoffs[0].Manifest.SourceJobID+".diff"), []byte("replaced"), 0600)
					}
					return out, err
				}
			}
			e.mu.Unlock()
			write := model.Task{PreferredProvider: tc.writer, Mode: "patch", ExecutionProfile: "implementation",
				DataClass: "synthetic", AllowedPaths: repo.AllowedPaths, Objective: "Set the file value",
				Acceptance: []model.Check{{ID: "value", Description: "Value becomes correct"}}}
			review := model.Task{PreferredProvider: tc.reviewer, Mode: "read_only", ExecutionProfile: "review",
				DataClass: "synthetic", AllowedPaths: repo.AllowedPaths, Objective: "Inspect the proposed change",
				Acceptance: []model.Check{{ID: "review", Description: "Review the change against its criterion"}}}
			if tc.value == "correct" || tc.value == "faulty" {
				read := review
				read.ExecutionProfile, read.Objective = "", "Report the snapshot value"
				submitted, err := e.Submit(model.Submission{RepoID: "test-repo", RequestID: "scoped-read", Task: read})
				if err != nil {
					t.Fatal(err)
				}
				readDone, err := e.Wait(t.Context(), submitted.ID, 45*time.Second)
				if err != nil || readDone.Status != model.Completed || readDone.Result == nil || readDone.Result.Summary != marker ||
					len(readDone.Attempts) != 1 || readDone.Attempts[0].Provider != tc.reviewer {
					for _, attempt := range readDone.Attempts {
						t.Logf("read attempt %d: %s %s", attempt.Number, attempt.Provider, attempt.Code)
					}
					t.Fatalf("read-only marker mismatch for %s: %s %s, matched %t (%v)", tc.reviewer, readDone.Status, readDone.Reason, readDone.Result != nil && readDone.Result.Summary == marker, err)
				}
			}
			queued, err := e.SubmitBatch(model.Batch{
				RepoID: "test-repo", RequestID: "cli-review", Independence: "distinct_provider",
				Items: []model.Item{
					{Key: "write", Task: write},
					{Key: "review", Task: review, DependsOn: []string{"write"}, HandoffFrom: []model.HandoffFrom{{Key: "write", Kind: "diff"}}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			done, err := e.Wait(t.Context(), queued.ID, 45*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			writer, err := e.Get(done.Children[0])
			if err != nil {
				t.Fatal(err)
			}
			reviewer, err := e.Get(done.Children[1])
			if err != nil {
				t.Fatal(err)
			}
			if tc.value == "malformed" {
				testMalformedCLIReviewRetry(t, e, done, writer, reviewer, tc.reviewer)
				return
			}
			if writer.Result == nil || writer.Result.Summary != marker || reviewer.Result == nil || reviewer.Result.Review == nil ||
				len(writer.Attempts) != 1 || len(reviewer.Attempts) != 1 {
				t.Fatalf("writer %s %s, attempts %d marker matched %t; reviewer %s %s, attempts %d verdict present %t",
					writer.Status, writer.Reason, len(writer.Attempts), writer.Result != nil && writer.Result.Summary == marker,
					reviewer.Status, reviewer.Reason, len(reviewer.Attempts), reviewer.Result != nil && reviewer.Result.Review != nil)
			}
			result := reviewer.Result.Review
			if result.SourceJobID != writer.ID || result.SourceAttempt != writer.Attempts[0].Number ||
				result.ArtifactSHA256 != model.Hash([]byte(writer.Diff)) ||
				writer.Attempts[0].Provider != tc.writer || reviewer.Attempts[0].Provider != tc.reviewer {
				t.Fatal("review binding mismatch")
			}
			if tc.value == "changed-after-dispatch" {
				if done.Status != model.Blocked || done.Reason != "HANDOFF_INVALID" || result.Verdict != "APPROVED" {
					t.Fatalf("review of replaced artifact: %s %s %s", done.Status, done.Reason, result.Verdict)
				}
				return
			}
			if tc.value == "correct" {
				if done.Status != model.Completed || result.Verdict != "APPROVED" {
					t.Fatal("good patch did not pass")
				}
				testSyntheticFinalReviewBindings(t, e, done, writer, reviewer)
			} else if done.Status != model.Blocked || done.Reason != "INDEPENDENT_REVIEW_NOT_APPROVED" ||
				result.Verdict != "CHANGES_REQUESTED" || len(result.Findings) != 1 || result.Findings[0].Severity != "high" {
				t.Fatal("faulty patch passed independent review")
			}
			e.mu.Lock()
			defer e.mu.Unlock()
			if !e.distinctTaken(reviewer, tc.writer) {
				t.Fatal("producer eligible to review own patch")
			}
			original := e.jobs[writer.ID]
			for _, reason := range []string{"other job", "wrong hash", "outside scope"} {
				invalid := original
				r := *original.Result
				invalid.Result = &r
				switch reason {
				case "other job":
					other := "another-job"
					if err := e.saveArtifact(other, []byte(writer.Diff)); err != nil {
						t.Fatal(err)
					}
					r.ArtifactID = other
				case "wrong hash":
					r.ArtifactSHA256 = model.Hash([]byte("wrong"))
				case "outside scope":
					r.Preimages = map[string]string{"private.txt": "other"}
				}
				e.jobs[writer.ID] = invalid
				if _, err := e.resolveHandoffs(reviewer); err == nil {
					t.Errorf("accepted %s", reason)
				}
			}
			e.jobs[writer.ID] = original
		})
	}
}

func testMalformedCLIReviewRetry(t *testing.T, e *Engine, parent, writer, reviewer model.Job, provider string) {
	t.Helper()
	if parent.Status != model.Failed || writer.Status != model.Completed || len(writer.Attempts) != 1 ||
		reviewer.Status != model.Failed || reviewer.Reason != "INVALID_OUTPUT" || len(reviewer.Attempts) != 1 ||
		reviewer.Attempts[0].Provider != provider || len(reviewer.Attempts[0].Handoffs) != 1 {
		t.Fatalf("unexpected malformed review state: parent %s, writer %s, review %s %s", parent.Status, writer.Status, reviewer.Status, reviewer.Reason)
	}
	original := model.Digest(reviewer.Attempts[0].Handoffs)
	// A resume must reject a changed producer attempt, even with identical diff bytes.
	e.mu.Lock()
	changed := e.jobs[writer.ID]
	changed.Attempts = slices.Clone(changed.Attempts)
	changed.Attempts[0].Number++
	e.jobs[writer.ID] = changed
	e.mu.Unlock()
	if _, err := e.Resume(reviewer.ID, "retry-review"); faultCode(err) != "HANDOFF_INVALID" {
		t.Errorf("resume with changed producer attempt: got %v", err)
	}
	e.mu.Lock()
	e.jobs[writer.ID] = writer
	e.mu.Unlock()
	if _, err := e.Resume(reviewer.ID, "retry-review"); err != nil {
		t.Fatal(err)
	}
	done, err := e.Wait(t.Context(), parent.ID, 45*time.Second)
	if err != nil || done.Status != model.Failed {
		t.Fatalf("retried batch: %s %v", done.Status, err)
	}
	retried, err := e.Get(reviewer.ID)
	if err != nil || retried.Reason != "INVALID_OUTPUT" || len(retried.Attempts) != 2 ||
		retried.Attempts[1].Provider != provider || model.Digest(retried.Attempts[1].Handoffs) != original {
		t.Fatalf("retried review: %s %s, attempts %d, err %v", retried.Status, retried.Reason, len(retried.Attempts), err)
	}
	producer, err := e.Get(writer.ID)
	if err != nil || len(producer.Attempts) != 1 || producer.Status != model.Completed {
		t.Fatal("producer rerun during review retry")
	}
	if _, err := e.Resume(reviewer.ID, "retry-again"); faultCode(err) != "INVALID_STATE" {
		t.Fatalf("expected retry exhaustion, got %v", err)
	}
}

func testSyntheticFinalReviewBindings(t *testing.T, e *Engine, parent, writer, reviewer model.Job) {
	t.Helper()
	for _, change := range []string{"artifact bytes", "source job", "source attempt", "review digest", "producer attempt", "missing review"} {
		t.Run(change, func(t *testing.T) {
			w, r, diff := writer, reviewer, []byte(writer.Diff)
			result, review := *r.Result, *r.Result.Review
			r.Result, result.Review = &result, &review
			switch change {
			case "artifact bytes":
				diff = []byte("changed after dispatch")
			case "source job":
				review.SourceJobID = "other-source"
			case "source attempt":
				review.SourceAttempt++
			case "review digest":
				review.ArtifactSHA256 = model.Hash([]byte("other patch"))
			case "producer attempt":
				w.Attempts = slices.Clone(w.Attempts)
				w.Attempts[0].Number++
			case "missing review":
				result.Review = nil
			}
			queued := parent
			queued.Status = model.Queued
			replay := Engine{cfg: e.cfg, artifacts: t.TempDir(), jobs: map[string]model.Job{w.ID: w, r.ID: r, queued.ID: queued}}
			if err := replay.saveArtifact(w.ID, diff); err != nil {
				t.Fatal(err)
			}
			replay.aggregate(queued)
			if got := replay.jobs[queued.ID]; got.Status != model.Blocked || got.Reason != "HANDOFF_INVALID" {
				t.Errorf("changed evidence accepted: %s %s", got.Status, got.Reason)
			}
		})
	}
}
