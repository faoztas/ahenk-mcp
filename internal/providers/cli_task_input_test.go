// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestCLIReadOnlyConsumesScopedSnapshot(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "worker")
			script := `#!/bin/sh
[ "$1" = -c ] && exit 1
cat > received
answer=$(sed -n 's/.*\(marker-[A-Za-z0-9]*\).*/\1/p' received)
answer=${answer:-missing}
`
			if provider == "claude" {
				script += `printf '{"subtype":"success","result":"%s","session_id":"fixture","usage":{"input_tokens":1,"output_tokens":1}}\n' "$answer"`
			} else {
				script += `echo '{"type":"thread.started","thread_id":"fixture"}'
printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$answer"
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'`
			}
			writeCodexWorkerFixture(t, bin, script)
			cap := model.Capability{Provider: provider, Model: "fixture", Status: "available", Mode: "cli"}
			reg := Registry{cliPaths: map[string]string{provider + "\x00fixture": bin}}
			task := model.Task{Objective: "Report the marker", Acceptance: []model.Check{{ID: "check", Description: "Return exactly the file value"}}, AllowedPaths: []string{"z.txt", "a.txt"}, DataClass: "synthetic", Mode: "read_only"}
			marker := "marker-" + rand.Text()
			files := map[string]string{"z.txt": marker, "a.txt": "other"}
			run := func() []byte {
				out, err := reg.Run(t.Context(), dir, cap, task, files, nil)
				if err != nil || out.Summary != marker {
					t.Fatalf("worker did not return snapshot marker: %v", err)
				}
				body, err := os.ReadFile(filepath.Join(dir, "received"))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Contains(body, []byte(task.Acceptance[0].Description)) || bytes.Contains(body, []byte(dir)) {
					t.Fatal("invalid scoped task input")
				}
				return body
			}
			first := run()
			slices.Reverse(task.AllowedPaths)
			if !bytes.Equal(first, run()) {
				t.Fatal("task input is not deterministic")
			}
			delete(files, "a.txt")
			files["excluded.txt"] = "excluded value"
			if _, err := reg.Run(t.Context(), dir, cap, task, files, nil); err == nil {
				t.Fatal("accepted out-of-scope context")
			}
			delete(files, "excluded.txt")
			files["z.txt"] = strings.Repeat("x", execution.MaxContext+1)
			if _, err := reg.Run(t.Context(), dir, cap, task, files, nil); err == nil {
				t.Fatal("accepted oversized context")
			}
			files["z.txt"] = "pii_classified"
			if _, err := reg.Run(t.Context(), dir, cap, task, files, nil); err == nil {
				t.Fatal("accepted classified snapshot")
			}
			files["z.txt"] = marker
			private := task
			private.DataClass = model.PrivateSourceData
			if _, err := reg.Run(t.Context(), dir, cap, private, files, nil); err == nil {
				t.Fatal("private source admitted without grant")
			}
			if _, err := reg.RunPrivate(t.Context(), dir, cap, private, files, nil, nil); err == nil {
				t.Fatal("missing private grant accepted")
			}
			bodyAfterDenials, err := os.ReadFile(filepath.Join(dir, "received"))
			if err != nil || !bytes.Equal(first, bodyAfterDenials) {
				t.Fatal("rejected inputs reached worker")
			}
			task.ExecutionProfile, task.Mode = model.TrustedLocalProfile, "patch"
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("pii_classified"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := reg.RunTrustedLocal(t.Context(), dir, dir, cap, task, []string{"z.txt"}); err == nil {
				t.Error("trusted worker admitted classified effective content")
			}
			if body, err := os.ReadFile(filepath.Join(dir, "received")); err != nil || !bytes.Equal(first, body) {
				t.Error("trusted worker launched before classification")
			}
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("clean"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = reg.RunTrustedLocal(t.Context(), dir, dir, cap, task, []string{"z.txt"})
			if err != nil {
				t.Fatal(err)
			}
			var input struct {
				WritePaths   []string      `json:"write_paths"`
				AllowedPaths []string      `json:"allowed_paths"`
				Acceptance   []model.Check `json:"acceptance"`
			}
			body, err := os.ReadFile(filepath.Join(dir, "received"))
			if err != nil {
				t.Fatal(err)
			}
			if json.Unmarshal(body, &input) != nil || !slices.Equal(input.WritePaths, []string{"z.txt"}) || !slices.Equal(input.AllowedPaths, []string{"a.txt", "z.txt"}) || !slices.Equal(input.Acceptance, task.Acceptance) {
				t.Fatal("lost trusted-local read/write scopes or acceptance")
			}
		})
	}
}

func TestHandoffTransportEligibility(t *testing.T) {
	task := model.Task{DataClass: "synthetic", Mode: "read_only", ExecutionProfile: "restricted"}
	cap := model.Capability{Provider: "agy", Mode: "headless", Status: "available", Model: agySyntheticModel, Fingerprint: agy154Fingerprint, Profiles: []model.ExecutionProfile{{Name: "restricted", Status: "verified"}}}
	if AllowsHandoff(cap, task) {
		t.Fatal("AGY 1.5.4 transport cannot accept handoffs")
	}
	cap.Fingerprint = agy153Fingerprint
	if !AllowsHandoff(cap, task) {
		t.Fatal("pinned headless handoff unavailable")
	}
	unsupported := task
	unsupported.Mode = "invalid"
	if AllowsHandoff(cap, unsupported) {
		t.Fatal("invalid AGY task mode admitted")
	}
	cap.Mode = "acp"
	if AllowsHandoff(cap, task) {
		t.Fatal("incorrect AGY transport")
	}
	for _, provider := range []string{"codex", "claude"} {
		cap = model.Capability{Provider: provider, Mode: "cli", Status: "available"}
		task.ExecutionProfile = "review"
		if !AllowsHandoff(cap, task) {
			t.Fatal("CLI reviewer unavailable")
		}
		private := task
		private.DataClass = model.PrivateSourceData
		if AllowsHandoff(cap, private) {
			t.Fatal("private CLI handoff admitted")
		}
	}
}

func TestCLIReviewInputRejectsUnboundMetadata(t *testing.T) {
	task := model.Task{ExecutionProfile: "review", Mode: "read_only", DataClass: "synthetic", AllowedPaths: []string{"value.txt"}}
	acceptance := []model.Check{{ID: "value", Description: "Matches expected value"}}
	const diff = "diff under review"
	registered := model.Handoff{
		Manifest: model.HandoffManifest{SourceJobID: "writer", SourceAttempt: 1, SnapshotID: "snapshot", Kind: "diff", SHA256: model.Hash([]byte(diff)), AcceptanceSHA256: model.Digest(acceptance), AcceptanceIDs: []string{"value"}},
		Content:  diff,
		Review:   &model.ReviewInput{ChangedPaths: []string{"value.txt"}, Acceptance: acceptance},
	}
	if _, err := cliTaskInput(task, nil, nil, []model.Handoff{registered}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*model.Handoff)
	}{
		{"missing source", func(h *model.Handoff) { h.Manifest.SourceJobID = "" }},
		{"missing attempt", func(h *model.Handoff) { h.Manifest.SourceAttempt = 0 }},
		{"missing snapshot", func(h *model.Handoff) { h.Manifest.SnapshotID = "" }},
		{"altered criterion", func(h *model.Handoff) { h.Review.Acceptance = nil }},
		{"unscoped metadata", func(h *model.Handoff) { h.Review.ChangedPaths = []string{"private.txt"} }},
		{"altered diff", func(h *model.Handoff) { h.Content = "different" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := registered
			review := *h.Review
			h.Review = &review
			tc.change(&h)
			if _, err := cliTaskInput(task, nil, nil, []model.Handoff{h}); err == nil {
				t.Fatal("invalid review input accepted")
			}
		})
	}
}
