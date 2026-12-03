// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

const codexOK = "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}\n{\"type\":\"turn.completed\"}\n"
const claudeOK = `{"type":"result","subtype":"success","result":"ok","is_error":false}`

func TestCodexTranscriptBoundsAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	writeCodexWorkerFixture(t, bin, "#!/bin/sh\ncat transcript\n")
	for _, tc := range []struct{ name, body string }{
		{"count", strings.Repeat("{\"type\":\"step\"}\n", 4096) + codexOK},
		{"bytes", strings.Repeat("{\"type\":\"step\",\"text\":\""+strings.Repeat("a", 65536)+"\"}\n", 128) + codexOK},
		{"malformed", codexOK + "{truncated\n"},
		{"missing_type", codexOK + "{}\n"},
		{"failed_before_success", "{\"type\":\"turn.failed\"}\n" + codexOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseCodexJSONL([]byte(tc.body)); !cliTestFault(err, "INVALID_OUTPUT") {
				t.Error("standalone parser accepted invalid transcript")
			}
			if err := os.WriteFile(filepath.Join(dir, "transcript"), []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if res, err := RunCodexCLI(t.Context(), dir, "", "", "", SandboxModeReadOnly, bin); res != nil || !cliTestFault(err, "INVALID_OUTPUT") {
				t.Error("worker accepted invalid transcript")
			}
		})
	}
}
func cliTestFault(err error, code string) bool {
	var fault *model.Fault
	return errors.As(err, &fault) && fault.Code == code
}

func TestClaudeTerminalEnvelope(t *testing.T) {
	if ev, output, err := parseClaudeResponse([]byte(claudeOK)); err != nil || !ev.TerminalVerified || output != "ok" {
		t.Fatal("explicit result/success rejected")
	}
	for _, body := range []string{`{"is_error":true,"result":"invalid"}` + "\n" + claudeOK, claudeOK + "\n{", claudeOK + "\n" + claudeOK} {
		if _, err := ParseClaudeJSON([]byte(body)); !cliTestFault(err, "INVALID_OUTPUT") {
			t.Error("accepted mixed terminal transcript")
		}
	}
}

func TestCodexColdProbeUsesCallerDeadline(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	script := "#!/bin/sh\nif [ \"$1\" != exec ]; then sleep 5.2; exit 1; fi\ncat <<'END'\n" + codexOK + "END\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if res, err := RunCodexCLI(ctx, dir, "", "", "", SandboxModeReadOnly, bin); err != nil || res.Output != "ok" {
		t.Fatalf("cold worker failed: %v", err)
	}
	t.Logf("cold worker including delayed guard: %v", time.Since(start))
}

func TestCLIReapsChildrenAfterLeaderExit(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "cli")
			output := codexOK
			if provider == "claude" {
				output = claudeOK + "\n"
			}
			script := "#!/bin/sh\n[ \"$1\" != --fixture-ready ] || exit 0\n[ \"$1\" != -c ] || exit 1\nsleep 40 &\necho $! > child.pid\ncat <<'END'\n" + output + "END\n"
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			readyCLIFixture(t, bin)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var err error
			if provider == "codex" {
				_, err = RunCodexCLI(ctx, dir, "", "", "", SandboxModeReadOnly, bin)
			} else {
				_, err = RunClaudeCLI(ctx, dir, "", "", SandboxModeReadOnly, bin)
			}
			b, e := os.ReadFile(filepath.Join(dir, "child.pid"))
			if e != nil {
				t.Fatal(e)
			}
			pid, e := strconv.Atoi(strings.TrimSpace(string(b)))
			if e != nil || pid <= 1 {
				t.Fatal("invalid fixture pid")
			}
			if alive := syscall.Kill(pid, 0); !errors.Is(alive, syscall.ESRCH) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Error("child survived")
			}
			if err != nil || ctx.Err() != nil {
				t.Fatalf("leader exit did not finish normally: %v", err)
			}
		})
	}
}

func TestCLIRouteRechecksBinaryBeforeSpawn(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			dir, e := filepath.EvalSymlinks(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			bin := filepath.Join(dir, "worker")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
				t.Fatal(err)
			}
			r := New(model.Config{Providers: []model.ProviderConfig{{ID: provider, Path: bin, Model: "fixture", AttestedAccount: "fixture"}}})
			var c model.Capability
			for _, v := range r.Candidates {
				if v.Provider == provider && v.Model == "fixture" {
					c = v
					break
				}
			}
			if c.Fingerprint == "" {
				t.Fatal("missing registered fingerprint")
			}
			marker := filepath.Join(dir, "spawned")
			if err := os.WriteFile(bin, []byte(fmt.Sprintf("#!/bin/sh\ntouch '%s'\nexit 1\n", marker)), 0700); err != nil {
				t.Fatal(err)
			}
			for _, trusted := range []bool{false, true} {
				task := model.Task{Objective: "check fixture", Mode: "read_only", DataClass: "synthetic", RoutingProfile: model.RoutingProfilePrice, AllowedPaths: []string{"fixture.txt"}}
				var err error
				if trusted {
					task.Mode = "patch"
					task.ExecutionProfile = model.TrustedLocalProfile
					task.PreferredProvider = provider
					_, err = r.RunTrustedLocal(t.Context(), dir, dir, c, task, []string{"fixture.txt"})
				} else {
					_, err = r.Run(t.Context(), dir, c, task, nil, nil)
				}
				if !cliTestFault(err, "BINARY_CHANGED") {
					t.Errorf("expected BINARY_CHANGED, got %v", err)
				}
				if _, err = os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("replacement executable ran")
				}
			}
		})
	}
}

func TestCodexRechecksBinaryAfterGuard(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "worker")
	// Replace the probe process with mv so the binary change does not also
	// introduce a shell child into the cleanup path under test.
	a := "#!/bin/sh\n[ \"$1\" != --fixture-ready ] || exit 0\n[ \"$1\" != -c ] || exec /bin/mv replacement worker\nexit 1\n"
	if err = os.WriteFile(bin, []byte(a), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "replacement"), []byte("#!/bin/sh\ntouch launched\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	readyCLIFixture(t, bin)
	r := Registry{cliPaths: map[string]string{"codex\x00fixture": bin}}
	c := model.Capability{Provider: "codex", Model: "fixture", Mode: "cli", Status: "available", Fingerprint: model.Hash([]byte(a))}
	task := model.Task{Mode: "read_only", Objective: "inspect", DataClass: "synthetic", RoutingProfile: model.RoutingProfilePrice}
	if _, err = r.Run(t.Context(), dir, c, task, nil, nil); !cliTestFault(err, "BINARY_CHANGED") {
		t.Fatalf("expected BINARY_CHANGED after probe, got %v", err)
	}
	if !execution.LeaseReleased(dir) {
		t.Fatal("probe worker lease was not released")
	}
	if _, err = os.Stat(filepath.Join(dir, "replacement")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("probe failed to install fixture replacement")
	}
	if _, err = os.Stat(filepath.Join(dir, "launched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("launched replacement after guard")
	}
	c.Fingerprint = ""
	if _, err = r.Run(t.Context(), dir, c, task, nil, nil); !cliTestFault(err, "BINARY_UNVERIFIED") {
		t.Fatalf("expected missing fingerprint to block price, got %v", err)
	}
	if _, err = os.Stat(filepath.Join(dir, "launched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("launched unverified price worker")
	}
}

func TestFutureCLIVersionsAndExplicitPins(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, version := range []string{"8.1.7", "9.0.0"} {
			path := writeVersionFixture(t, version, "exit 1\n")
			fp, err := Fingerprint(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, pin := range []string{"", fp, model.Hash([]byte("other"))} {
				cfg := model.ProviderConfig{ID: provider, Path: path, Model: "fixture", ExpectedBinarySHA256: pin}
				r := New(model.Config{Providers: []model.ProviderConfig{cfg}})
				found := false
				for _, c := range r.Candidates {
					if c.Provider != provider {
						continue
					}
					if c.Model == "fixture" {
						found = true
						if (c.Status == "available") != (pin == "" || pin == fp) || c.Fingerprint != fp {
							t.Errorf("future %s worker %+v", provider, c)
						}
					}
					if pin != "" && pin != fp && c.Status == "available" {
						t.Errorf("mismatched %s worker also offered %s", provider, c.Model)
					}
				}
				if !found {
					t.Fatal("missing observed worker")
				}
			}
		}
	}
}
