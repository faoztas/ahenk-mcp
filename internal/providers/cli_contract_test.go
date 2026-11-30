// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

// Timed fixtures can spend seconds in macOS executable assessment on their
// first launch. Exercise the inert setup action before timing the protocol.
func readyCLIFixture(t *testing.T, bin string) {
	t.Helper()
	if err := exec.CommandContext(t.Context(), bin, "--fixture-ready").Run(); err != nil {
		t.Fatalf("fixture setup: %v", err)
	}
}

// Worker-only mocks model an unconfigured Ahenk entry. Protocol/config tests
// provide their own probe implementation to exercise both configuration paths.
func writeCodexWorkerFixture(t *testing.T, path, script string) {
	t.Helper()
	const setup = "#!/bin/sh\ncase \"$1\" in --fixture-ready) exit 0 ;; -c) exit 1 ;; esac\n"
	if err := os.WriteFile(path, []byte(setup+strings.TrimPrefix(script, "#!/bin/sh\n")), 0700); err != nil {
		t.Fatal(err)
	}
	readyCLIFixture(t, path)
}

func TestCodexWorkspaceWriteCurrentCLI(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("offline argv check requires Codex CLI")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	for _, mode := range []SandboxMode{SandboxModeReadOnly, SandboxModeWorkspaceWrite} {
		t.Run(string(mode), func(t *testing.T) {
			args, err := BuildCodexArgs("offline-test", "low", mode, dir)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bin, append(args, "--help")...)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "CODEX_HOME=" + dir}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("CLI rejected %s argv: %v\n%s", mode, err, out)
			}
		})
	}
}

func TestCLITerminalAndFaultContract(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "mock")
	const wrapper = "#!/bin/sh\n[ \"$1\" != --fixture-ready ] || exit 0\n[ \"$1\" != -c ] || exit 0\n. ./fixture.sh\n"
	if err := os.WriteFile(bin, []byte(wrapper), 0700); err != nil {
		t.Fatal(err)
	}

	readyCLIFixture(t, bin)
	for _, tc := range []struct{ name, provider, script, code, reason string }{
		{"partial", "codex", `echo '{"type":"item.completed","item":{"type":"agent_message","text":"partial"}}'`, "INVALID_OUTPUT", ""},
		{"partial_second_turn", "codex", `printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}' '{"type":"turn.completed"}' '{"type":"turn.started"}' '{"type":"item.completed","item":{"type":"agent_message","text":"partial"}}'`, "INVALID_OUTPUT", ""},
		{"result_only", "claude", `echo '{"result":"partial"}'`, "INVALID_OUTPUT", ""},
		{"wrong_type", "claude", `echo '{"type":"assistant","subtype":"success","result":"partial"}'`, "INVALID_OUTPUT", ""},
		{"bad_error_flag", "claude", `echo '{"type":"result","subtype":"success","result":"partial","is_error":"true"}'`, "INVALID_OUTPUT", ""},
		{"truncated_final", "claude", `echo '{"type":"result","subtype":"success","result":"ok"}'; echo '{'`, "INVALID_OUTPUT", ""},
		{"argv", "codex", `echo "error: unexpected argument --PRIVATE_MARKER found" >&2; exit 2`, "EXECUTION_FAILED", "cli_invalid_arguments"},
		{"argv_with_usage", "codex", `echo 'Usage: codex exec'; echo 'error: unexpected argument PRIVATE_MARKER' >&2; exit 2`, "EXECUTION_FAILED", "cli_invalid_arguments"},
		{"auth_with_banner", "codex", `echo 'Codex CLI'; echo '401 unauthorized PRIVATE_MARKER' >&2; exit 1`, "AUTH_REQUIRED", ""},
		{"config", "codex", `echo "Error: failed to load bootstrap configuration PRIVATE_MARKER" >&2; exit 1`, "EXECUTION_FAILED", "cli_invalid_config"},
		{"argv", "claude", `echo "error: unknown option --PRIVATE_MARKER" >&2; exit 1`, "EXECUTION_FAILED", "cli_invalid_arguments"},
		{"config", "claude", `echo "Invalid MCP configuration: PRIVATE_MARKER" >&2; exit 1`, "EXECUTION_FAILED", "cli_invalid_config"},
		{"auth_stderr_with_config", "claude", `echo '{"is_error":true,"error":{"message":"Invalid MCP configuration"}}'; echo '401 unauthorized PRIVATE_MARKER' >&2; exit 1`, "AUTH_REQUIRED", ""},
		{"typed_config_over_stderr", "claude", `echo '{"is_error":true,"error":{"message":"Invalid MCP configuration: PRIVATE_MARKER"}}'; echo 'aborted PRIVATE_MARKER' >&2; exit 1`, "EXECUTION_FAILED", "cli_invalid_config"},
		{"config_error_json", "claude", `echo '{"is_error":true,"error":{"message":"Invalid MCP configuration: PRIVATE_MARKER"}}'; exit 1`, "EXECUTION_FAILED", "cli_invalid_config"},
		{"oversized_stderr", "claude", `dd if=/dev/zero bs=65536 count=16 1>&2 2>/dev/null; echo "429 PRIVATE_MARKER" >&2; exit 1`, "RATE_LIMIT", ""},
		{"process", "codex", `echo "PRIVATE_MARKER" >&2; exit 1`, "EXECUTION_FAILED", ""},
		{"auth", "claude", `echo '{"is_error":true,"result":"authentication PRIVATE_MARKER"}'`, "AUTH_REQUIRED", ""},
		{"rate", "codex", `echo '{"type":"turn.failed","error":{"message":"overloaded PRIVATE_MARKER"}}'`, "RATE_LIMIT", ""},
	} {
		t.Run(tc.provider+"/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "fixture.sh"), []byte(tc.script+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			var res *CLIRunResult
			if tc.provider == "codex" {
				res, err = RunCodexCLI(t.Context(), dir, "", "", "", SandboxModeReadOnly, bin)
			} else {
				res, err = RunClaudeCLI(t.Context(), dir, "", "", SandboxModeReadOnly, bin)
			}
			var fault *model.Fault
			if res != nil {
				t.Fatal("accepted incomplete or failed CLI result")
			}
			if !errors.As(err, &fault) {
				t.Fatalf("expected structured fault, got %T (%v)", err, err)
			}
			if fault.Code != tc.code || fault.ProviderReason != tc.reason {
				t.Fatalf("expected %s/%s; got %s/%s", tc.code, tc.reason, fault.Code, fault.ProviderReason)
			}
			data, err := json.Marshal(fault)
			if err != nil || strings.Contains(string(data), "PRIVATE_MARKER") {
				t.Fatal("fault exposed raw diagnostic")
			}
		})
	}
}

func TestCodexRecursionGuardCancellation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	bin := filepath.Join(dir, "codex")
	// Record the probe PID after startup. A cancelled probe must be reaped
	// before Run returns and the worker must never start.
	script := `#!/bin/sh
[ "$1" != --fixture-ready ] || exit 0
if [ "$1" = exec ]; then touch worker-started; exit 0; fi
echo "$$" > probe.pid
exec sleep 30
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	readyCLIFixture(t, bin)
	cancelStartedCLI(t, filepath.Join(dir, "probe.pid"), func(ctx context.Context) error {
		_, err := RunCodexCLI(ctx, dir, "", "", "", SandboxModeReadOnly, bin)
		return err
	})
	if _, err := os.Stat(filepath.Join(dir, "worker-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("worker ran after cancellation")
	}
}

func TestCLIStderrBound(t *testing.T) {
	var capture cliStderr
	for _, input := range []string{"first", strings.Repeat("x", 1<<20), "last"} {
		if n, err := capture.Write([]byte(input)); n != len(input) || err != nil {
			t.Fatal("failed to drain stderr")
		}
	}
	got := capture.String()
	if len(got) > (32<<10)+1 || !strings.HasPrefix(got, "first") || !strings.HasSuffix(got, "last") {
		t.Fatal("stderr capture lost bounds or diagnostic ends")
	}
}

// Wait for the actual probe or worker child, then measure cancellation. A cold
// executable must not let the test pass before the target process even exists.
func cancelStartedCLI(t *testing.T, pidFile string, run func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var pid int
	for pid <= 1 {
		select {
		case err := <-done:
			t.Fatalf("CLI returned before child startup: %v", err)
		case <-ctx.Done():
			t.Fatal("CLI child failed to start")
		case <-ticker.C:
			data, _ := os.ReadFile(pidFile)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("CLI cancellation exceeded four seconds")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("CLI process survived cancellation")
	}
}

func TestTrustedCLIWorkerLease(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			attempt := filepath.Join(t.TempDir(), "attempt")
			if err := execution.NewAttemptDir(attempt); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AHENK_FIXTURE_ATTEMPT", attempt)
			work := t.TempDir()
			bin := filepath.Join(t.TempDir(), "worker")
			script := `#!/bin/sh
stage=worker
[ "$1" != -c ] || stage=probe
if [ ! -e "$AHENK_FIXTURE_ATTEMPT/.worker.cleaned" ] && ( : <&3 ) 2>/dev/null; then
    echo held > "$stage.lease"
fi
[ "$stage" != probe ] || exit 1
`
			if provider == "codex" {
				script += `echo '{"type":"thread.started","thread_id":"fixture"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed"}'`
			} else {
				script += `echo '{"type":"result","subtype":"success","result":"ok","session_id":"fixture"}'`
			}
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c := model.Capability{Provider: provider, Model: "fixture", Status: "available"}
			r := Registry{cliPaths: map[string]string{provider + "\x00fixture": bin}}
			task := model.Task{Mode: "patch", ExecutionProfile: model.TrustedLocalProfile, DataClass: "synthetic"}
			run := func() error {
				_, err := r.RunTrustedLocal(t.Context(), attempt, work, c, task, []string{"fixture.txt"})
				return err
			}
			if err := run(); err != nil {
				t.Fatal(err)
			}
			stages := []string{"worker"}
			if provider == "codex" {
				stages = append(stages, "probe")
			}
			for _, stage := range stages {
				if _, err := os.Stat(filepath.Join(work, stage+".lease")); err != nil {
					t.Errorf("%s did not inherit the active attempt lease", stage)
				}
			}
			if !execution.LeaseReleased(attempt) {
				t.Fatal("successful cleanup left attempt quarantined")
			}
			// Model the durable state left when a controller dies before marking cleanup.
			lease, err := execution.OpenWorkerLease(attempt)
			if err != nil {
				t.Fatal(err)
			}
			lease.Close()
			if err := run(); !errors.Is(err, execution.ErrCleanup) || execution.LeaseReleased(attempt) {
				t.Error("worker reused an unconfirmed attempt")
			}
		})
	}
}

func TestCLIUnconfirmedStopKeepsLeaseQuarantined(t *testing.T) {
	attempt := filepath.Join(t.TempDir(), "attempt")
	if err := execution.NewAttemptDir(attempt); err != nil {
		t.Fatal(err)
	}
	lease, err := execution.OpenWorkerLease(attempt)
	if err != nil {
		t.Fatal(err)
	}
	if err := finishCLIProcess(attempt, lease, syscall.EPERM); !errors.Is(err, execution.ErrCleanup) {
		t.Fatalf("unconfirmed stop returned %v", err)
	}
	if _, err := lease.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("parent retained lease fd after cleanup failure")
	}
	if execution.LeaseReleased(attempt) {
		t.Fatal("unconfirmed stop released attempt")
	}
}
