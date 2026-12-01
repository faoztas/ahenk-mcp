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
	"strings"
	"testing"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestCodexCLIArgs_SandboxModes(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	// 1. Read-only sandbox mode
	roArgs, err := BuildCodexArgs("gpt-5-sol", "medium", SandboxModeReadOnly, "/tmp/work")
	if err != nil {
		t.Fatalf("unexpected error building read-only args: %v", err)
	}
	roJoined := strings.Join(roArgs, " ")
	if strings.Contains(roJoined, "--full-auto") {
		t.Errorf("read-only mode should not contain --full-auto: %s", roJoined)
	}
	if !strings.Contains(roJoined, "--sandbox read-only") {
		t.Errorf("read-only mode should specify '--sandbox read-only': %s", roJoined)
	}
	if !strings.Contains(roJoined, "-C /tmp/work") {
		t.Errorf("args should include working directory: %s", roJoined)
	}

	// 2. Workspace-write sandbox mode
	rwArgs, err := BuildCodexArgs("gpt-5-sol", "high", SandboxModeWorkspaceWrite, "/tmp/work")
	if err != nil {
		t.Fatalf("unexpected error building workspace-write args: %v", err)
	}
	rwJoined := strings.Join(rwArgs, " ")
	if !strings.Contains(rwJoined, `approval_policy="never"`) || strings.Contains(rwJoined, "--full-auto") {
		t.Errorf("workspace-write mode must select noninteractive approvals: %s", rwJoined)
	}
	if !strings.Contains(rwJoined, "--sandbox workspace-write") {
		t.Errorf("workspace-write mode must specify '--sandbox workspace-write': %s", rwJoined)
	}
	if !strings.Contains(rwJoined, `model_reasoning_effort="high"`) {
		t.Errorf("args should contain reasoning effort: %s", rwJoined)
	}
}

// Only the configuration subcommands reach the real CLI. The wrapper translates
// worker argv into "mcp list" so this test cannot start a worker or an MCP server.
func TestRunCodexCLI_RecursionGuardConfig(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("offline parser check requires the Codex CLI")
	}
	wrapper := filepath.Join(t.TempDir(), "codex-wrapper")
	script := `#!/bin/sh
set -eu
[ "$1" != --fixture-ready ] || exit 0
[ -f config.toml ] && [ "$AHENK_CHILD_SESSION" = 1 ] || exit 4
parser() {
  env -i HOME="$HOME" CODEX_HOME="$HOME" PATH=/usr/bin:/bin "$TEST_CODEX" "$@"
}
if [ "$1" != exec ]; then
  case " $* " in
    *" mcp get ahenk "*) parser "$@"; exit $? ;;
    *) exit 2 ;;
  esac
fi
while [ "$#" -gt 0 ]; do
  if [ "$1" = -c ]; then
    case "$2" in mcp_servers.*) guard=$2 ;; esac
  fi
  shift
done
parser -c "$guard" mcp list --json > servers.json
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	readyCLIFixture(t, wrapper)
	for name, entry := range map[string]string{
		"absent": "",
		"stdio":  "[mcp_servers.ahenk]\ncommand = 'ahenk-stdio'\n",
		"http":   "[mcp_servers.ahenk]\nurl = 'http://127.0.0.1:1/mcp'\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("TEST_CODEX", bin)
			config := "[mcp_servers.sibling]\ncommand = 'sibling-stdio'\n" + entry
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := RunCodexCLI(t.Context(), dir, "", "low", "", SandboxModeReadOnly, wrapper); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "servers.json"))
			if err != nil {
				t.Fatal(err)
			}
			var servers []struct {
				Name      string
				Enabled   *bool
				Transport struct{ Command, URL string }
			}
			if err := json.Unmarshal(data, &servers); err != nil {
				t.Fatal(err)
			}
			seen := make(map[string]bool)
			for _, server := range servers {
				if server.Enabled == nil {
					t.Fatalf("missing enabled flag for %q", server.Name)
				}
				seen[server.Name] = *server.Enabled
				if server.Name == "ahenk" {
					switch name {
					case "stdio":
						if server.Transport.Command != "ahenk-stdio" {
							t.Fatal("stdio command changed")
						}
					case "http":
						if server.Transport.URL != "http://127.0.0.1:1/mcp" {
							t.Fatal("HTTP endpoint changed")
						}
					case "absent":
						if server.Transport.Command != "/usr/bin/false" {
							t.Fatal("missing disabled placeholder")
						}
					}
				}
				if server.Name == "sibling" && server.Transport.Command != "sibling-stdio" {
					t.Fatalf("sibling transport changed: %s", data)
				}
			}
			if enabled, ok := seen["ahenk"]; !ok || enabled || !seen["sibling"] || len(servers) != 2 {
				t.Fatalf("unexpected effective MCP config: %s", data)
			}
		})
	}
}

func TestCodexCLIArgs_EffortValidation(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	testCases := []struct {
		name     string
		input    string
		expected string
	}{
		{"empty defaults to medium", "", "medium"},
		{"low allowed", "low", "low"},
		{"medium allowed", "medium", "medium"},
		{"high allowed", "high", "high"},
		{"xhigh allowed", "xhigh", "xhigh"},
		{"max maps to xhigh", "max", "xhigh"},
		{"MAX maps to xhigh", "MAX", "xhigh"},
		{"case insensitive and trimmed", "  HIGH  ", "high"},
		{"command injection fallback", `medium" -c malicious="1`, "medium"},
		{"unsupported effort fallback", "ultra_max", "medium"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			args, err := BuildCodexArgs("gpt-5-sol", tc.input, SandboxModeWorkspaceWrite, "/tmp/work")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			expectedFlag := `model_reasoning_effort="` + tc.expected + `"`
			joined := strings.Join(args, " ")
			if !strings.Contains(joined, expectedFlag) {
				t.Errorf("expected %q in args, got: %s", expectedFlag, joined)
			}
			if strings.Contains(tc.input, "malicious") && strings.Contains(joined, "malicious") {
				t.Errorf("injection payload leaked into args: %s", joined)
			}
		})
	}
}

func TestRunCodexCLI_Success(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex")
	script := `#!/bin/sh
echo '{"type":"thread.started","thread_id":"sess-codex-123"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"Refactoring completed successfully"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":150,"output_tokens":42}}'
exit 0
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	res, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "medium", "Refactor network parser", SandboxModeWorkspaceWrite, mockBin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil {
		t.Fatal("expected non-nil CLIRunResult")
	}

	if res.Output != "Refactoring completed successfully" {
		t.Errorf("expected output 'Refactoring completed successfully', got %q", res.Output)
	}
	if res.InputTokens != 150 || res.OutputTokens != 42 {
		t.Errorf("unexpected tokens: %d in / %d out (expected 150/42)", res.InputTokens, res.OutputTokens)
	}
	if res.Evidence.SessionSHA256 != model.Hash([]byte("sess-codex-123")) {
		t.Error("worker evidence must contain the session digest")
	}
	if !res.Evidence.StartupVerified {
		t.Error("expected StartupVerified to be true")
	}
	if !res.Evidence.TerminalVerified {
		t.Error("expected TerminalVerified to be true")
	}
	if len(res.RawEvents) != 3 {
		t.Errorf("expected 3 raw events, got %d", len(res.RawEvents))
	}
}

func TestRunCodexCLI_RateLimitError(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex_429")
	script := `#!/bin/sh
echo '{"type":"thread.started","thread_id":"sess-codex-429"}'
echo '{"type":"turn.failed","error":{"message":"usage_limit_reached (429): rate limit exceeded"}}'
exit 1
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "high", "Heavy task", SandboxModeWorkspaceWrite, mockBin)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "RATE_LIMIT" {
		if !strings.Contains(err.Error(), "RATE_LIMIT") {
			t.Fatalf("expected RATE_LIMIT error, got %v", err)
		}
	}
}

func TestRunCodexCLI_ProcessGroupTermination_NoOrphans(t *testing.T) {
	tempDir := t.TempDir()
	childPidFile := filepath.Join(tempDir, "child.pid")
	mockBin := filepath.Join(tempDir, "mock_codex_slow")

	// Script spawns a background grandchild sleep and records its PID
	script := `#!/bin/sh
[ "$1" = exec ] || exit 0
trap 'wait; exit 0' TERM
sleep 60 &
echo $! > "` + childPidFile + `"
echo '{"type":"thread.started","thread_id":"sess-codex-slow"}'
while true; do
  sleep 0.05
done
`
	writeCodexWorkerFixture(t, mockBin, script)

	cancelStartedCLI(t, childPidFile, func(ctx context.Context) error {
		_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "low", "Timeout task", SandboxModeWorkspaceWrite, mockBin)
		return err
	})
}

func TestRunCodexCLI_SandboxFlagInvocation(t *testing.T) {
	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "args.log")
	mockBin := filepath.Join(tempDir, "mock_codex_args")

	script := `#!/bin/sh
if [ "$1" != exec ]; then exit "${MOCK_PROBE_STATUS:-0}"; fi
echo "$@" > "` + logFile + `"
echo '{"type":"thread.started","thread_id":"sess-1"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
exit 0
`
	if err := os.WriteFile(mockBin, []byte(script), 0755); err != nil {
		t.Fatalf("failed to write mock binary: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// This first normal invocation intentionally uses the fresh, cold executable.
	start := time.Now()
	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "low", "Inspect", SandboxModeReadOnly, mockBin)
	t.Logf("cold mock probe and read-only worker took %v", time.Since(start))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read log: %v", err)
	}
	roArgs := string(logged)
	if !strings.Contains(roArgs, "-c mcp_servers.ahenk.enabled=false") {
		t.Errorf("configured Ahenk guard missing: %s", roArgs)
	}
	if !strings.Contains(roArgs, "--sandbox read-only") {
		t.Errorf("expected '--sandbox read-only' in args: %s", roArgs)
	}
	if strings.Contains(roArgs, "--full-auto") {
		t.Errorf("read-only mode should not contain --full-auto: %s", roArgs)
	}

	// 2. Run with SandboxModeWorkspaceWrite
	t.Setenv("MOCK_PROBE_STATUS", "1")
	_, err = RunCodexCLI(ctx, tempDir, "gpt-5-sol", "low", "Edit", SandboxModeWorkspaceWrite, mockBin)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	logged, err = os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read log: %v", err)
	}
	rwArgs := string(logged)
	if !strings.Contains(rwArgs, `-c mcp_servers.ahenk={enabled=false,command="/usr/bin/false"}`) {
		t.Errorf("absent Ahenk guard missing: %s", rwArgs)
	}
	if !strings.Contains(rwArgs, "--sandbox workspace-write") {
		t.Errorf("expected '--sandbox workspace-write' in args: %s", rwArgs)
	}
	if !strings.Contains(rwArgs, `approval_policy="never"`) || strings.Contains(rwArgs, "--full-auto") {
		t.Errorf("expected noninteractive approvals in args: %s", rwArgs)
	}
}

func TestRunCodexCLI_OverloadedError_HTTP529(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex_529")
	script := `#!/bin/sh
echo '{"type":"thread.started","thread_id":"sess-codex-529"}'
echo '{"type":"turn.failed","error":{"message":"server is overloaded (HTTP 529): please retry later"}}'
exit 1
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "high", "Heavy task", SandboxModeWorkspaceWrite, mockBin)
	if err == nil {
		t.Fatal("expected error, got nil")
	}

	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "RATE_LIMIT" {
		t.Fatalf("expected RATE_LIMIT fault for overloaded 529 error, got %v", err)
	}
}

func TestRunCodexCLI_NonZeroExitWithSummaryReturnsError(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex_fail_summary")
	script := `#!/bin/sh
echo '{"type":"thread.started","thread_id":"sess-codex-fail"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"partial message before crash"}}'
echo "fatal runtime error" >&2
exit 1
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "medium", "Task", SandboxModeWorkspaceWrite, mockBin)
	if err == nil {
		t.Fatal("expected error on non-zero exit even with non-empty agent_message, got nil")
	}

	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "EXECUTION_FAILED" {
		t.Fatalf("expected EXECUTION_FAILED fault, got %v", err)
	}
}

func TestRunCodexCLI_EmptyStdoutExitZeroReturnsInvalidOutput(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex_empty")
	script := `#!/bin/sh
exit 0
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "medium", "Task", SandboxModeWorkspaceWrite, mockBin)
	if err == nil {
		t.Fatal("expected INVALID_OUTPUT error on empty stdout, got nil")
	}

	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "INVALID_OUTPUT" {
		t.Fatalf("expected INVALID_OUTPUT fault, got %v", err)
	}
}

func TestRunCodexCLI_StreamErrorPriorityPreserved(t *testing.T) {
	cases := []struct {
		name     string
		firstErr string
		wantCode string
	}{
		{
			name:     "RATE_LIMIT not overwritten by generic error",
			firstErr: `{"type":"error","message":"rate limit exceeded (429)"}`,
			wantCode: "RATE_LIMIT",
		},
		{
			name:     "AUTH_REQUIRED not overwritten by generic error",
			firstErr: `{"type":"error","message":"401 unauthorized: not logged in"}`,
			wantCode: "AUTH_REQUIRED",
		},
		{
			name:     "AUTH_REQUIRED matches invalid_api_key and credit balance",
			firstErr: `{"type":"error","message":"invalid_api_key: check your credit balance"}`,
			wantCode: "AUTH_REQUIRED",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			mockBin := filepath.Join(tempDir, "mock_codex_prio")
			script := "#!/bin/sh\n" +
				`echo '{"type":"thread.started","thread_id":"sess-prio"}'` + "\n" +
				"echo '" + tc.firstErr + "'\n" +
				`echo '{"type":"turn.failed","error":{"message":"generic turn failure"}}'` + "\n" +
				"exit 1\n"
			writeCodexWorkerFixture(t, mockBin, script)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "medium", "Task", SandboxModeWorkspaceWrite, mockBin)
			if err == nil {
				t.Fatal("expected error, got nil")
			}

			var fault *model.Fault
			if !errors.As(err, &fault) || fault.Code != tc.wantCode {
				t.Fatalf("expected %s fault, got %v", tc.wantCode, err)
			}
		})
	}
}

func TestRunCodexCLI_PropagatesChildDepth(t *testing.T) {
	t.Setenv("AHENK_CHILD_SESSION", "1")
	t.Setenv("AHENK_CHILD_DEPTH", "1")
	t.Setenv("AHENK_MAX_DEPTH", "3")

	tempDir := t.TempDir()
	envLog := filepath.Join(tempDir, "env.log")
	mockBin := filepath.Join(tempDir, "mock_codex_depth")
	script := `#!/bin/sh
printf "AHENK_CHILD_DEPTH=%s\nAHENK_MAX_DEPTH=%s\n" "$AHENK_CHILD_DEPTH" "$AHENK_MAX_DEPTH" > "` + envLog + `"
echo '{"type":"thread.started","thread_id":"sess-depth"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
exit 0
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if _, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "low", "Depth test", SandboxModeReadOnly, mockBin); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	got, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("failed to read env log: %v", err)
	}
	want := "AHENK_CHILD_DEPTH=2\nAHENK_MAX_DEPTH=3\n"
	if string(got) != want {
		t.Fatalf("child env mismatch:\ngot:\n%s\nwant:\n%s", string(got), want)
	}
}

func TestRunCodexCLI_ScannerErrReturnsInvalidOutput(t *testing.T) {
	tempDir := t.TempDir()
	mockBin := filepath.Join(tempDir, "mock_codex_longline")
	script := `#!/bin/sh
echo '{"type":"thread.started","thread_id":"sess-long"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"partial before oversized line"}}'
dd if=/dev/zero bs=65536 count=17 2>/dev/null | tr '\0' 'x'
printf '\n'
exit 0
`
	writeCodexWorkerFixture(t, mockBin, script)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	_, err := RunCodexCLI(ctx, tempDir, "gpt-5-sol", "medium", "Oversized line", SandboxModeReadOnly, mockBin)
	if err == nil {
		t.Fatal("expected INVALID_OUTPUT error on scanner error, got nil")
	}

	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "INVALID_OUTPUT" {
		t.Fatalf("expected INVALID_OUTPUT fault, got %v", err)
	}
}

func TestParseCodexJSONL_AuthKeywordsAndScannerError(t *testing.T) {
	for _, keyword := range []string{"authentication failed", "credit balance exhausted", "invalid_api_key provided"} {
		payload := `{"type":"error","message":"` + keyword + `"}` + "\n"
		_, err := ParseCodexJSONL([]byte(payload))
		var fault *model.Fault
		if !errors.As(err, &fault) || fault.Code != "AUTH_REQUIRED" {
			t.Fatalf("keyword %q: expected AUTH_REQUIRED fault, got %v", keyword, err)
		}
	}

	// Oversized line (> 1 MiB) should trigger sc.Err() -> INVALID_OUTPUT instead of returning nil.
	oversized := `{"type":"thread.started","thread_id":"sess-ok"}` + "\n" + strings.Repeat("x", (1024*1024)+64) + "\n"
	_, err := ParseCodexJSONL([]byte(oversized))
	var fault *model.Fault
	if !errors.As(err, &fault) || fault.Code != "INVALID_OUTPUT" {
		t.Fatalf("oversized JSONL line: expected INVALID_OUTPUT fault from sc.Err(), got %v", err)
	}
}
