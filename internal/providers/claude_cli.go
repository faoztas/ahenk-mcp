// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

var allowedClaudeEfforts = map[string]bool{
	"low":    true,
	"medium": true,
	"high":   true,
	"max":    true,
}

func sanitizeClaudeEffort(effort string) string {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	if normalized == "xhigh" {
		return "max"
	}
	if allowedClaudeEfforts[normalized] {
		return normalized
	}
	return ""
}

// BuildClaudeArgs constructs the command-line arguments for the Claude CLI subprocess.
func BuildClaudeArgs(modelID string, _ string, sandbox SandboxMode) []string {
	return BuildClaudeArgsWithEffort(modelID, "", sandbox)
}

// BuildClaudeArgsWithEffort constructs the command-line arguments for the Claude CLI subprocess with optional reasoning effort.
func BuildClaudeArgsWithEffort(modelID, effort string, sandbox SandboxMode) []string {
	args := []string{"--print", "--output-format", "json"}
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	if sanitized := sanitizeClaudeEffort(effort); sanitized != "" {
		args = append(args, "--effort", sanitized)
	}
	if sandbox == SandboxModeReadOnly {
		args = append(args, "--permission-mode", "plan", "--tools", "Read,Grep,Glob")
	} else {
		args = append(args, "--permission-mode", "acceptEdits", "--allowedTools", "Read,Edit,Write,Grep,Glob", "--disallowedTools", "Bash,WebFetch,WebSearch,NotebookEdit")
	}
	args = append(args, "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`)
	return args
}

func claudeArgs(modelID, mode string) ([]string, error) {
	sb := SandboxModeWorkspaceWrite
	if mode == "read_only" || mode == "analysis" || mode == "review" {
		sb = SandboxModeReadOnly
	}
	return BuildClaudeArgs(modelID, "", sb), nil
}

// RunClaudeCLI executes the Claude CLI in a subprocess with process group isolation and JSON parsing.
func RunClaudeCLI(ctx context.Context, worktreeDir string, modelID string, prompt string, sandbox SandboxMode, binPath string) (*CLIRunResult, error) {
	return RunClaudeCLIWithEffort(ctx, worktreeDir, modelID, "", prompt, sandbox, binPath)
}

// RunClaudeCLIWithEffort executes the Claude CLI in a subprocess with process group isolation, effort propagation, and JSON parsing.
func RunClaudeCLIWithEffort(ctx context.Context, worktreeDir string, modelID string, effort string, prompt string, sandbox SandboxMode, binPath string) (*CLIRunResult, error) {
	return runClaudeCLI(ctx, "", worktreeDir, modelID, effort, prompt, sandbox, binPath, workerEnv(worktreeDir, model.Task{}), nil)
}

func runClaudeCLI(ctx context.Context, attemptDir, worktreeDir, modelID, effort, prompt string, sandbox SandboxMode, binPath string, env []string, onStart func()) (*CLIRunResult, error) {
	if binPath == "" {
		binPath = "claude"
	}
	args := BuildClaudeArgsWithEffort(modelID, effort, sandbox)

	capture, err := captureCLI(ctx, attemptDir, worktreeDir, binPath, args, env, prompt, "CLAUDE_LAUNCH_FAILED", onStart)
	if err != nil {
		return nil, err
	}
	evidence, output, parseErr := parseClaudeResponse(capture.stdout)
	if capture.exitErr != nil {
		exitFault := cliFailure(capture.stderr.String(), "EXECUTION_FAILED")
		var fault *model.Fault
		if errors.As(parseErr, &fault) {
			if fault.Code == "RATE_LIMIT" || fault.Code == "AUTH_REQUIRED" {
				return nil, fault
			}
			if fault.ProviderReason != "" && exitFault.Code == "EXECUTION_FAILED" {
				fault.Code = "EXECUTION_FAILED"
				return nil, fault
			}
		}
		return nil, exitFault
	}
	if parseErr != nil {
		return nil, parseErr
	}
	return &CLIRunResult{Output: output, Evidence: evidence, InputTokens: int(evidence.InputTokens), OutputTokens: int(evidence.OutputTokens)}, nil
}

// ParseClaudeJSON parses claude JSON output.
func ParseClaudeJSON(data []byte) (model.CLIRunEvidence, error) {
	evidence, _, err := parseClaudeResponse(data)
	return evidence, err
}

func parseClaudeResponse(data []byte) (model.CLIRunEvidence, string, error) {
	ev := model.CLIRunEvidence{}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return ev, "", model.Error("INVALID_OUTPUT", "no json output")
	}

	var obj map[string]any
	if err := json.Unmarshal([]byte(text), &obj); err != nil {
		// Preserve older wrappers' plain-text banners, but never discard an
		// earlier response object or malformed structured record.
		last := strings.LastIndexByte(text, '\n')
		if last < 0 {
			return ev, "", model.Error("INVALID_OUTPUT", "invalid terminal JSON")
		}
		for prior := range strings.SplitSeq(text[:last], "\n") {
			prior = strings.TrimSpace(prior)
			if strings.HasPrefix(prior, "{") || strings.HasPrefix(prior, "[") {
				return ev, "", model.Error("INVALID_OUTPUT", "multiple or incomplete Claude CLI records")
			}
		}
		obj = nil
		if json.Unmarshal([]byte(text[last+1:]), &obj) != nil {
			return ev, "", model.Error("INVALID_OUTPUT", "invalid terminal JSON")
		}

	}
	if obj == nil {
		return ev, "", model.Error("INVALID_OUTPUT", "no json output")
	}

	if sid, ok := obj["session_id"].(string); ok && strings.TrimSpace(sid) != "" {
		ev.SessionSHA256 = model.Hash([]byte(sid))
		ev.StartupVerified = true
	}

	resultStr, _ := obj["result"].(string)

	if usage, ok := obj["usage"].(map[string]any); ok {
		if v, ok := usage["input_tokens"].(float64); ok {
			ev.InputTokens = int64(v)
		}
		if v, ok := usage["output_tokens"].(float64); ok {
			ev.OutputTokens = int64(v)
		}
	}

	isErr, validErrorFlag := obj["is_error"].(bool)
	typ, _ := obj["type"].(string)
	subtype, _ := obj["subtype"].(string)

	var errType, errMsg string
	if errObj, ok := obj["error"].(map[string]any); ok {
		errType, _ = errObj["type"].(string)
		errMsg, _ = errObj["message"].(string)
	} else if errStr, ok := obj["error"].(string); ok {
		errMsg = errStr
	}

	if isErr || typ == "error" || (subtype != "" && subtype != "success") || obj["error"] != nil {
		return ev, "", cliFailure(strings.Join([]string{typ, subtype, errType, errMsg, resultStr}, " "), "INVALID_OUTPUT")
	}

	// Older CLI fixtures omit type on an identified success envelope.
	_, hasType := obj["type"]
	_, hasErrorFlag := obj["is_error"]
	validType := typ == "result" || (!hasType && ev.StartupVerified)
	if !validType || subtype != "success" || (hasErrorFlag && !validErrorFlag) || strings.TrimSpace(resultStr) == "" {
		return ev, "", model.Error("INVALID_OUTPUT", "Claude CLI did not return a successful result.")
	}
	ev.TerminalVerified = true
	return ev, resultStr, nil
}
