// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

// SandboxMode represents sandbox execution constraints for Codex CLI.
type SandboxMode string

const (
	SandboxModeReadOnly       SandboxMode = "read-only"
	SandboxModeWorkspaceWrite SandboxMode = "workspace-write"
)

// CLIRunEvidence is an alias to model.CLIRunEvidence for package convenience.
type CLIRunEvidence = model.CLIRunEvidence

// CodexJSONLEvent captures an individual event object from Codex CLI's streaming JSONL output.
type CodexJSONLEvent struct {
	Type     string         `json:"type"`
	ThreadID string         `json:"thread_id,omitempty"`
	Item     map[string]any `json:"item,omitempty"`
	Usage    map[string]any `json:"usage,omitempty"`
	Error    map[string]any `json:"error,omitempty"`
	Message  string         `json:"message,omitempty"`
	Raw      map[string]any `json:"-"`
}

func (e *CodexJSONLEvent) UnmarshalJSON(data []byte) error {
	type Alias CodexJSONLEvent
	var a Alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*e = CodexJSONLEvent(a)
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err == nil {
		e.Raw = raw
	}
	return nil
}

// CLIRunResult holds the summarized and raw results of a Codex CLI execution.
type CLIRunResult struct {
	Output       string
	InputTokens  int
	OutputTokens int
	Evidence     model.CLIRunEvidence
	RawEvents    []CodexJSONLEvent
}

var allowedCodexEfforts = map[string]bool{
	"low":    true,
	"medium": true,
	"high":   true,
	"xhigh":  true,
}

func sanitizeCodexEffort(effort string) string {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	if normalized == "max" {
		return "xhigh"
	}
	if allowedCodexEfforts[normalized] {
		return normalized
	}
	return "medium"
}

// BuildCodexArgs constructs arguments for the Codex CLI on PATH.
func BuildCodexArgs(modelID, effort string, sandbox SandboxMode, work string) ([]string, error) {
	guard, err := codexRecursionGuard(context.Background(), "", "codex", work, workerEnv(work, model.Task{}))
	if err != nil {
		return nil, err
	}
	return codexCommandArgs(modelID, sanitizeCodexEffort(effort), sandbox, work, guard), nil
}

const disableAhenk = "mcp_servers.ahenk.enabled=false"

// Codex merges server tables by field. Supplying a command conflicts with a
// configured HTTP URL, while setting only enabled leaves an absent transport invalid.
func codexRecursionGuard(ctx context.Context, attemptDir, binPath, work string, env []string) (string, error) {
	probeCtx := ctx
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	probe := exec.CommandContext(probeCtx, binPath, "-c", disableAhenk, "mcp", "get", "ahenk")
	probe.Dir, probe.Env = work, env
	probe.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	probe.Cancel = func() error { return syscall.Kill(-probe.Process.Pid, syscall.SIGKILL) }
	// Only use the exit status. Config values must stay out of the worker logs.
	if err := probeCtx.Err(); err != nil {
		return "", err
	}
	lease, err := startCLIProcess(probe, attemptDir)
	if errors.Is(err, execution.ErrCleanup) {
		return "", execution.ErrCleanup
	}
	if err == nil {
		err = probe.Wait()
		if cleanup := finishCLIProcess(attemptDir, lease, execution.StopProcessGroup(probe.Process.Pid)); cleanup != nil {
			return "", cleanup
		}
	}
	if probeCtx.Err() != nil {
		return "", probeCtx.Err()
	}
	if err == nil {
		return disableAhenk, nil
	}
	return `mcp_servers.ahenk={enabled=false,command="/usr/bin/false"}`, nil
}

func codexCommandArgs(modelID, effort string, sandbox SandboxMode, work, guard string) []string {
	args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "-c", `approval_policy="never"`}
	if sandbox == SandboxModeReadOnly {
		args = append(args, "--sandbox", "read-only")
	} else {
		args = append(args, "--sandbox", "workspace-write")
	}
	if modelID != "" {
		args = append(args, "-m", modelID)
	}
	if effort != "" {
		args = append(args, "-c", `model_reasoning_effort="`+effort+`"`)
	}
	args = append(args, "-c", guard)
	if work != "" {
		args = append(args, "-C", work)
	}
	return args
}

// RunCodexCLI executes the native codex CLI in a subprocess with process group isolation and streaming JSONL parsing.
func RunCodexCLI(ctx context.Context, worktreeDir string, modelID string, effort string, prompt string, sandbox SandboxMode, binPath string) (*CLIRunResult, error) {
	return runCodexCLI(ctx, "", worktreeDir, modelID, sanitizeCodexEffort(effort), prompt, sandbox, binPath, "", workerEnv(worktreeDir, model.Task{}), nil)
}

func runCodexCLI(ctx context.Context, attemptDir, worktreeDir, modelID, effort, prompt string, sandbox SandboxMode, binPath, expectedFingerprint string, env []string, onStart func()) (*CLIRunResult, error) {
	if binPath == "" {
		binPath = "codex"
	}
	guard, err := codexRecursionGuard(ctx, attemptDir, binPath, worktreeDir, env)
	if err != nil {
		return nil, err
	}
	args := codexCommandArgs(modelID, effort, sandbox, worktreeDir, guard)

	// The separate config probe can take time. Check the selected binary
	// again immediately before starting the worker.
	if err := verifyCLIBinary(binPath, expectedFingerprint); err != nil {
		return nil, err
	}
	capture, err := captureCLI(ctx, attemptDir, worktreeDir, binPath, args, env, prompt, "CODEX_LAUNCH_FAILED", onStart)
	if err != nil {
		return nil, err
	}
	return parseCodexResponse(capture.stdout, capture.exitErr, capture.stderr.String(), true)
}

// ParseCodexJSONL verifies a complete transcript without retaining the raw events.
func ParseCodexJSONL(data []byte) (model.CLIRunEvidence, error) {
	result, err := parseCodexResponse(data, nil, "", false)
	if err != nil {
		return model.CLIRunEvidence{}, err
	}
	return result.Evidence, nil
}

func parseCodexResponse(data []byte, exitErr error, stderr string, retain bool) (*CLIRunResult, error) {
	const maxEvents = 4096
	if len(data) > maxCLIStdoutBytes {
		return nil, model.Error("INVALID_OUTPUT", "Codex CLI transcript exceeded the size limit.")
	}
	var evidence model.CLIRunEvidence
	var output string
	var events []CodexJSONLEvent
	var streamErr *model.Fault
	var malformed bool
	count := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 4096), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		count++
		if count > maxEvents {
			return nil, model.Error("INVALID_OUTPUT", "Codex CLI transcript exceeded the event limit.")
		}
		var ev CodexJSONLEvent
		if json.Unmarshal(line, &ev) != nil || ev.Type == "" {
			malformed = true
			continue
		}
		if retain {
			events = append(events, ev)
		}
		switch ev.Type {
		case "thread.started":
			if ev.ThreadID != "" {
				evidence.SessionSHA256 = model.Hash([]byte(ev.ThreadID))
				evidence.StartupVerified = true
			}
		case "turn.started":
			evidence.TerminalVerified = false
			output = ""
		case "item.completed":
			if ev.Item != nil {
				if itemType, _ := ev.Item["type"].(string); itemType == "agent_message" {
					if txt, ok := ev.Item["text"].(string); ok {
						evidence.TerminalVerified = false
						output = txt
					}
				}
			}
		case "turn.completed":
			if ev.Usage != nil {
				if v, ok := ev.Usage["input_tokens"].(float64); ok {
					evidence.InputTokens = int64(v)
				}
				if v, ok := ev.Usage["output_tokens"].(float64); ok {
					evidence.OutputTokens = int64(v)
				}
			}
			evidence.TerminalVerified = true
		case "turn.failed", "error":
			msg := ""
			if ev.Error != nil {
				msg, _ = ev.Error["message"].(string)
			}
			if ev.Message != "" && msg == "" {
				msg = ev.Message
			}
			fault := cliFailure(msg, "INVALID_OUTPUT")
			if streamErr == nil || (streamErr.Code == "INVALID_OUTPUT" && fault.Code != "INVALID_OUTPUT") {
				streamErr = fault
			}
		}
	}
	if streamErr != nil {
		return nil, streamErr
	}
	if exitErr != nil {
		return nil, cliFailure(stderr, "EXECUTION_FAILED")
	}
	if malformed || sc.Err() != nil {
		return nil, model.Error("INVALID_OUTPUT", "Invalid Codex CLI event.")
	}
	if !evidence.TerminalVerified || strings.TrimSpace(output) == "" {
		return nil, model.Error("INVALID_OUTPUT", "Codex CLI did not return a completed response.")
	}
	return &CLIRunResult{Output: output, Evidence: evidence, InputTokens: int(evidence.InputTokens), OutputTokens: int(evidence.OutputTokens), RawEvents: events}, nil
}
