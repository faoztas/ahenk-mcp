// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestScopedCLIUsesAdmittedDepth(t *testing.T) {
	// A shared leader can have its own unrelated child session.
	t.Setenv("AHENK_CHILD_SESSION", "1")
	t.Setenv("AHENK_CHILD_DEPTH", "3")
	t.Setenv("AHENK_MAX_DEPTH", "1")
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "worker")
			script := `#!/bin/sh
[ "$1" = -c ] && exit 1
answer="$AHENK_CHILD_SESSION/$AHENK_CHILD_DEPTH/$AHENK_MAX_DEPTH"
`
			if provider == "claude" {
				script += `printf '{"subtype":"success","result":"%s","session_id":"fixture","usage":{"input_tokens":1,"output_tokens":1}}\n' "$answer"`
			} else {
				script += `echo '{"type":"thread.started","thread_id":"fixture"}'
printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$answer"
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'`
			}
			if provider == "codex" {
				writeCodexWorkerFixture(t, bin, script)
			} else if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c := model.Capability{Provider: provider, Model: "fixture", Status: "available", Mode: "cli"}
			r := Registry{cliPaths: map[string]string{provider + "\x00fixture": bin}}
			for _, tc := range []struct {
				depth, limit int
				want         string
			}{
				{2, 3, "1/2/3"}, {1, 0, "1/1/1"}, {1, 4, "1/1/4"}, {0, 0, "1/4/1"},
			} {
				task := model.Task{WorkerDepth: tc.depth, MaxDepth: tc.limit, Objective: "inspect fixture", AllowedPaths: []string{"fixture.txt"}, Mode: "read_only", DataClass: "synthetic", Acceptance: []model.Check{{ID: "ok", Description: "inspect fixture"}}}
				out, err := r.Run(t.Context(), dir, c, task, map[string]string{"fixture.txt": "test"}, nil)
				if err != nil || out.Summary != tc.want {
					t.Errorf("depth %d, limit %d: got %q, %v; want %s", tc.depth, tc.limit, out.Summary, err, tc.want)
				}
			}
		})
	}
}

func TestDirectWorkerDepthLimit(t *testing.T) {
	for _, tc := range []struct {
		host          string
		request, want int
	}{{"", 3, 3}, {"2", 3, 2}, {"4", 0, 4}, {"", 0, 1}} {
		t.Setenv("AHENK_MAX_DEPTH", tc.host)
		_, got := DepthFromEnv(workerEnv("", model.Task{MaxDepth: tc.request}))
		if got != tc.want {
			t.Errorf("host %q, request %d: got limit %d, want %d", tc.host, tc.request, got, tc.want)
		}
	}
}

func TestWorkerBrowserOutsideWorktree(t *testing.T) {
	t.Setenv("BROWSER", "parent-browser")
	var browsers []string
	for _, entry := range workerEnv(t.TempDir(), model.Task{}) {
		if browser, ok := strings.CutPrefix(entry, "BROWSER="); ok {
			browsers = append(browsers, browser)
		}
	}
	if !slices.Equal(browsers, []string{"/usr/bin/false"}) {
		t.Errorf("worker browser = %q, want only /usr/bin/false", browsers)
	}
}
