// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	strict "encoding/json/v2"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

const (
	agy153Fingerprint = "dfaf54852553d89ee8f38b54502deb379f9fe3f194c7f7ea5db05466e4c4bd59"
	agy154Fingerprint = "80abff019289adf481215c544da080d6d5a31d2ef1af4cea1e42fa9aeb673e22"
	agySignature      = `anchor apple generic and certificate leaf[subject.OU] = "EQHXZ8M8AV"`
	agySmokeAllowed   = "ALLOW_RESTRICTED_SYNTHETIC"
)

// AGYIdentityMatches identifies the audited pilot model and executable.
func AGYIdentityMatches(modelID, fingerprint string) bool {
	return modelID == agySyntheticModel && fingerprint == agy153Fingerprint
}

// A digest identifies the worker. Signature, quota and profile checks establish admission.
func AGYWorkerIdentityMatches(modelID, fingerprint string) bool {
	return model.ValidID(modelID) && AGYModelFamily(modelID) != "" && model.ValidSHA256(fingerprint)
}

// Historical writer evidence applies only to the binary and model that produced it.
func agyTrustedProfile(modelID, fp string) bool {
	return modelID == agySyntheticModel && (fp == agy153Fingerprint || fp == agy154Fingerprint)
}

func Family(provider string) string {
	switch provider {
	case "agy", "agy-headless", "agy-acp":
		return "agy"
	case "codex", "codex-cli":
		return "codex"
	case "claude", "claude-cli":
		return "claude"
	case "opencode":
		return "opencode"
	case "acp":
		return "acp"
	case "ollama", "local":
		return "local"
	default:
		return provider
	}
}

func AllowsHandoff(c model.Capability, t model.Task) bool {
	if c.AuditValidUntil != nil || t.DataClass != "synthetic" && t.DataClass != model.PrivateSourceData {
		return false
	}
	switch c.Provider {
	case "codex", "claude":
		return c.Status == "available" && c.Mode == "cli" && t.DataClass == "synthetic" && t.Mode == "read_only" && t.ExecutionProfile == "review"
	case "agy":
		return c.Mode == "headless" && AGYIdentityMatches(c.Model, c.Fingerprint) &&
			(t.Mode == "read_only" || t.Mode == "patch") && !t.NativeChild && t.FollowUp == "" &&
			slices.Contains([]string{"", "restricted", "analysis", "review"}, t.ExecutionProfile) && AllowsAGYProfile(c, t)
	case "opencode":
		return c.Fingerprint == openCodeFingerprint && c.Mode == "tool_free" && t.Mode == "read_only"
	default:
		return c.Mode == "fixture"
	}
}

func agyProfiles() []model.ExecutionProfile {
	return []model.ExecutionProfile{
		{Name: "restricted", Status: "unverified", Reason: "CONTEXT_AND_MESSAGE_SCOPE_UNVERIFIED"},
		{Name: "analysis", Status: "unverified", Reason: "SCOPED_SNAPSHOT_PILOT_UNAVAILABLE"},
		{Name: "review", Status: "unverified", Reason: "SCOPED_SNAPSHOT_PILOT_UNAVAILABLE"},
		{Name: "implementation", Status: "disabled", Reason: "WRITER_ISOLATION_UNVERIFIED"},
		{Name: model.TrustedLocalProfile, Status: "unverified", Reason: "TRUSTED_LOCAL_REPO_OPT_IN_REQUIRED"},
	}
}

// ObservedAGYProfile records the selected capability's verified profile. The
// worker account attestation must independently match the receipt's account.
func ObservedAGYProfile(c model.Capability, t model.Task) *model.ScopedExecutionProfile {
	if c.Provider != "agy" || c.Mode != "headless" || !AllowsAGYProfile(c, t) {
		return nil
	}
	account := c.AttestedAccount
	if c.Cost != nil && c.Cost.Account != "" {
		account = c.Cost.Account
	}
	if account == "" {
		return nil
	}
	if matches, _ := (model.PrivateRoute{ExpectedAccount: account}).AccountMatches(c); !matches {
		return nil
	}
	name := agyExecutionProfile(c, t)
	for _, p := range c.Profiles {
		if p.Name == name && p.Status == "verified" {
			route := model.CostRoute{Provider: c.Provider, Model: c.Model, Adapter: c.Mode,
				Fingerprint: c.Fingerprint, Account: account, Scope: t.AttemptScope()}
			return &model.ScopedExecutionProfile{Route: route, Name: name, Status: p.Status, TaskClass: t.TaskClass}
		}
	}
	return nil
}

func AllowsAGYProfile(c model.Capability, t model.Task) bool {
	if c.Fingerprint != "" && !AGYIdentityMatches(c.Model, c.Fingerprint) && t.ExecutionProfile != model.TrustedLocalProfile &&
		(t.Mode != "read_only" || t.ExecutionProfile == "review") {
		return false
	}
	name := agyExecutionProfile(c, t)
	if name == model.TrustedLocalProfile && !agyTrustedProfile(c.Model, c.Fingerprint) {
		return false
	}
	if t.DataClass != "synthetic" || (name == "analysis" || name == "review") && t.Mode != "read_only" {
		return false
	}
	if name == "restricted" && t.Mode == "patch" && c.Fingerprint != "" && !AGYIdentityMatches(c.Model, c.Fingerprint) {
		return false
	}
	return slices.ContainsFunc(c.Profiles, func(p model.ExecutionProfile) bool {
		return p.Name == name && (p.Status == "verified" || name != "implementation" && p.Status == "preflight_required")
	})
}

func agyExecutionProfile(c model.Capability, t model.Task) string {
	name := t.ExecutionProfile
	if name == "" {
		switch {
		case t.Mode == "patch" || slices.ContainsFunc(c.Profiles, func(p model.ExecutionProfile) bool {
			return p.Name == "restricted" && p.Status == "preflight_required"
		}):
			name = "restricted"
		case t.TaskClass == "review":
			name = "review"
		default:
			name = "analysis"
		}
	}
	return name
}

// AttestAGYAccount distinguishes an invalid binary from a signed worker whose
// native /usage response does not identify its signed-in account.
func AttestAGYAccount(ctx context.Context, cfg model.ProviderConfig, _ string) (string, error) {
	if _, err := verifyAGY(ctx, cfg); err != nil {
		return "", err
	}
	return "", model.Error("ACCOUNT_ATTESTATION_REQUIRED", "AGY native usage does not identify the account")
}

func agyUnverifiedCost() *model.CostEvidence {
	return &model.CostEvidence{Policy: "SUBSCRIPTION_ONLY", Status: "ZERO_COST_UNVERIFIED", Documented: "UNKNOWN", RuntimeVerified: "UNKNOWN"}
}

func agyArgs(modelID, work string) ([]string, error) {
	settings := map[string]any{
		"useG1Credits": false, "modelProvider": "", "agentMode": "", "toolPermission": "request-review",
		"allowNonWorkspaceAccess": false, "disableSlashCommands": work != "",
		"permissions": map[string]any{"deny": []string{"read_file(*)", "write_file(*)", "command(*)", "read_url(*)", "execute_url(*)", "mcp(*)"}},
	}
	if work != "" {
		settings["trustedWorkspaces"] = []string{work}
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return []string{"--model", modelID, "--settings", string(data), "--log-file", os.DevNull}, nil
}

type AGYProbe struct {
	BinaryVersion   string              `json:"binary_version,omitempty"`
	Fingerprint     string              `json:"fingerprint"`
	Model           string              `json:"model"`
	UsageCommand    bool                `json:"usage_command_succeeded"`
	Reason          string              `json:"reason"`
	Admission       string              `json:"admission"`
	AdmissionReason string              `json:"admission_reason,omitempty"`
	Cost            *model.CostEvidence `json:"cost"`
	Quotas          []Quota             `json:"quotas,omitempty"`
}

func verifyAGY(ctx context.Context, config model.ProviderConfig) (string, error) {
	if config.ID != "agy" {
		return "", model.Error("BINARY_UNVERIFIED", "AGY requires the native provider")
	}
	return verifyAGYSignedBinary(ctx, config)
}

func verifyAGYSignedBinary(ctx context.Context, config model.ProviderConfig) (string, error) {
	fp, err := Fingerprint(config.Path)
	if err != nil {
		return "", model.Error("BINARY_UNVERIFIED", "AGY executable is unavailable or untrusted")
	}
	if config.ExpectedBinarySHA256 != "" && fp != config.ExpectedBinarySHA256 {
		return fp, model.Error("BINARY_CHANGED", "AGY executable does not match the audited binary")
	}
	if err := exec.CommandContext(ctx, codesignBin, "--verify", "--strict", "-R="+agySignature, config.Path).Run(); err != nil {
		return fp, signatureCommandError(ctx, err, model.Error("BINARY_UNVERIFIED", "AGY executable failed signature verification"))
	}
	return fp, verifyCLIBinary(config.Path, fp)
}

// ProbeAGY calls the local /usage command without model inference. Its
// subscription windows do not attest the effective headless credit setting.
func ProbeAGY(ctx context.Context, config model.ProviderConfig, dir string) (AGYProbe, error) {
	out, err := probeAGY(ctx, config, dir, false)
	if err != nil {
		return out, err
	}
	out.BinaryVersion = observedBinaryVersion(ctx, config.Path)
	return out, verifyCLIBinary(config.Path, out.Fingerprint)
}

func probeAGY(ctx context.Context, config model.ProviderConfig, dir string, audited bool) (AGYProbe, error) {
	out := AGYProbe{Model: config.Model, Admission: "BLOCKED", Cost: agyUnverifiedCost()}
	if !model.ValidID(config.Model) {
		return out, model.Error("MODEL_UNVERIFIED", "AGY probe requires an exact model")
	}
	fp, err := verifyAGY(ctx, config)
	out.Fingerprint = fp
	config.ExpectedBinarySHA256 = fp
	if err != nil {
		return out, err
	}
	args, err := agyArgs(config.Model, "")
	if err != nil {
		return out, err
	}
	args = append(args, "--print-timeout", "8s", "--output-format", "json", "-p", "/usage")
	cmd := exec.Command(config.Path, args...)
	stdout, stderr, err := runUsage(ctx, cmd, dir)
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	if _, check := verifyAGY(checkCtx, config); check != nil {
		return out, check
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err == execution.ErrCleanup {
		return out, err
	}
	now := time.Now().UTC()
	out.Reason, out.AdmissionReason = "USAGE_UNAVAILABLE", "ZERO_COST_UNVERIFIED"
	if code := agyFailure(string(stderr)); code == "AUTH_REQUIRED" || code == "PERMISSION_DENIED" {
		out.Reason, out.AdmissionReason = code, code
		return out, nil
	}
	usage, ok := decodeAGYUsage(stdout, now, config.Model)
	if err != nil || !ok {
		var response struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(stdout, &response)
		switch {
		case agyFailure(string(stdout)) == "AUTH_REQUIRED":
			out.Reason, out.AdmissionReason = "AUTH_REQUIRED", "AUTH_REQUIRED"
		case strings.Contains(strings.ToLower(response.Error), "invalid model") || strings.Contains(strings.ToLower(response.Error), "invalid --model"):
			out.Reason, out.AdmissionReason = "MODEL_UNAVAILABLE", "MODEL_UNAVAILABLE"
		}
		return out, nil
	}
	out.UsageCommand, out.Quotas = true, usage
	out.Reason = "EFFECTIVE_CREDITS_SETTING_NOT_ATTESTED"
	switch {
	case !config.EnableSynthetic:
		out.AdmissionReason = "POLICY_DENIED"
	case !AGYWorkerIdentityMatches(config.Model, fp):
		out.AdmissionReason = "MODEL_UNVERIFIED"
	default:
		reserve := 0.0
		if audited {
			reserve = auditQuotaReserve
		}
		if fault := checkAGYFamilyQuota(out.Quotas, AGYModelFamily(config.Model), reserve, now); fault != nil {
			out.AdmissionReason = fault.Code
			break
		}
		out.Admission, out.AdmissionReason = agySmokeAllowed, ""
		out.Cost = &model.CostEvidence{Policy: "SUBSCRIPTION_ONLY", Status: "DOCUMENTED_COST_PROTECTION",
			Documented: "VERIFIED", RuntimeVerified: "UNKNOWN", Account: "SAME_NATIVE_CLI_CONTEXT"}
	}
	return out, nil
}

func decodeAGYUsage(stdout []byte, now time.Time, modelID string) ([]Quota, bool) {
	var response struct {
		Command       json.RawMessage   `json:"command"`
		Status        string            `json:"status"`
		DeniedActions []json.RawMessage `json:"denied_actions"`
	}
	if strict.Unmarshal(stdout, &response) != nil || response.Status != "SUCCESS" || len(response.DeniedActions) != 0 {
		return nil, false
	}
	var command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Description string `json:"description"`
				Buckets     []struct {
					ID        string     `json:"id"`
					Remaining *float64   `json:"remaining_fraction"`
					Reset     *time.Time `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	}
	if strict.Unmarshal(response.Command, &command) != nil {
		if json.Unmarshal(response.Command, &command.Name) != nil {
			return nil, false
		}
	}
	if strings.TrimPrefix(command.Name, "/") != "usage" {
		return nil, false
	}
	var quotas []Quota
	seen := map[string]bool{}
	requireMembership := knownAGYFamily(modelID) == "" && modelID != ""
	matchedGroup := false
	for _, group := range command.Data.Groups {
		includeGroup := !requireMembership || namedAGYQuotaGroup(group.Description, modelID)
		if requireMembership && includeGroup {
			if matchedGroup {
				return nil, false
			}
			matchedGroup = true
		}
		for _, bucket := range group.Buckets {
			_, family, window := agyBucket(bucket.ID)
			if family == "" {
				continue
			}
			if seen[bucket.ID] {
				return nil, false
			}
			seen[bucket.ID] = true
			if !includeGroup {
				continue
			}
			q := Quota{Provider: "agy", Bucket: bucket.ID, Family: family, WindowMinutes: window, Unit: "percent",
				State: "UNKNOWN", Source: "agy_usage", AccountMatch: "SAME_NATIVE_CLI_CONTEXT", ObservedAt: now, ResetAt: bucket.Reset}
			if bucket.Remaining != nil && *bucket.Remaining >= 0 && *bucket.Remaining <= 1 {
				remaining := *bucket.Remaining * 100
				q.State, q.Remaining = "KNOWN", &remaining
				if remaining == 0 {
					q.State = "EXHAUSTED"
				}
			}
			quotas = append(quotas, q.At(now))
		}
	}
	return quotas, true
}

// A rotating model must be named by the group publishing its own native
// quota buckets. The CLI names the base model here and the effort in its slug.
func namedAGYQuotaGroup(description, modelID string) bool {
	names, ok := strings.CutPrefix(description, "Models within this group: ")
	if !ok {
		return false
	}
	return slices.ContainsFunc(strings.Split(names, ","), func(name string) bool {
		base := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "-")
		if base == modelID {
			return true
		}
		effort, ok := strings.CutPrefix(modelID, base+"-")
		return ok && slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, effort)
	})
}

type AGYPolicy struct {
	NativeChildRole              string
	WritePaths                   []string
	Root                         string
	Agent                        string
	Profile                      string
	Paths                        []string
	Tools                        []string
	Commands                     []string
	ChildAndMessageScopeVerified bool
	WriterIsolationVerified      bool
}

type AGYResult struct {
	promptWritten bool
	Model         string
	Session       string
	Text          string
	Structured    json.RawMessage
	Usage         AGYUsage
}

type AGYUsage struct {
	Input  int64 `json:"input_tokens"`
	Output int64 `json:"output_tokens"`
	Total  int64 `json:"total_tokens"`
}

type agyTool struct {
	Name          string          `json:"name"`
	RawParameters json.RawMessage `json:"parameters"`
	Output        json.RawMessage `json:"output"`
	Error         *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type agyChild struct {
	TypeName     string   `json:"type_name"`
	Role         string   `json:"role"`
	Conversation string   `json:"conversation_id"`
	Workspaces   []string `json:"workspace_uris"`
}

func (p AGYPolicy) nativeChildLink(step agyStep) string {
	if len(step.Subagent.Children) != 1 {
		return "CHILD_METADATA_MISSING_OR_MULTIPLE"
	}
	child := step.Subagent.Children[0]
	if !model.ValidID(child.Conversation) {
		return "CHILD_ID_MISSING"
	}
	if len(child.Workspaces) != 1 {
		return "CHILD_WORKSPACE_MISSING_OR_MULTIPLE"
	}
	if !p.scopedNativeChild(step, map[string]bool{step.Session: true}) {
		return "CHILD_OWNERSHIP_UNVERIFIED"
	}
	return "CHILD_OWNERSHIP_VERIFIED"
}

func agyNativeInvocationFailure(state, message string) (string, string) {
	message = strings.ToLower(message)
	code := agyFailure(message)
	switch {
	case state == "DENIED" || code == "PERMISSION_DENIED":
		return "PERMISSION_DENIED", "AGY_CHILD_PERMISSION_DENIED"
	case strings.Contains(message, "unknown agent"), strings.Contains(message, "unknown subagent"),
		strings.Contains(message, "agent not found"), strings.Contains(message, "not a valid subagent"),
		strings.Contains(message, "invalid agent"), strings.Contains(message, "not eligible"):
		return "MODEL_UNAVAILABLE", "AGY_CHILD_CONFIGURATION_INVALID"
	case strings.Contains(message, "unsupported"), strings.Contains(message, "not supported"):
		return "MODEL_UNAVAILABLE", "AGY_CHILD_INVOCATION_UNSUPPORTED"
	case strings.Contains(message, "timeout"), strings.Contains(message, "deadline exceeded"):
		return "ATTEMPT_TIMEOUT", "AGY_CHILD_TIMEOUT"
	case code != "INVALID_OUTPUT":
		return code, "AGY_CHILD_PROVIDER_FAILURE"
	default:
		return "INVALID_OUTPUT", "AGY_CHILD_INVOCATION_ERROR"
	}
}

func agyFailure(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.Contains(s, "soft-denied"), strings.Contains(s, "soft_denied"), strings.Contains(s, "permission denied"),
		strings.Contains(s, "permission required"), strings.Contains(s, "permission_denied"),
		strings.Contains(s, "permission check failed"), strings.Contains(s, "user denied permission"),
		strings.Contains(s, "permission") && (strings.Contains(s, "cannot prompt") || strings.Contains(s, "not allowed in headless")):
		return "PERMISSION_DENIED"
	case strings.Contains(s, "authentication required"), strings.Contains(s, "auth_required"), strings.Contains(s, "not logged in"):
		return "AUTH_REQUIRED"
	case strings.Contains(s, "rate limit"), strings.Contains(s, "quota exceeded"), strings.Contains(s, "quota exhausted"),
		strings.Contains(s, "resource_exhausted"):
		return "RATE_LIMIT"
	case strings.Contains(s, "timeout"), strings.Contains(s, "deadline exceeded"):
		return "ATTEMPT_TIMEOUT"
	default:
		return "INVALID_OUTPUT"
	}
}

func (p AGYPolicy) inScope(name string) bool {
	if !filepath.IsAbs(name) {
		return model.SafePath(name) && model.InScope(name, p.Paths)
	}
	relative, inside := model.Within(p.Root, name)
	return inside && filepath.Clean(name) == name && model.SafePath(relative) && model.InScope(relative, p.Paths)
}

func agyProviderFault(code, source, message string) *model.Fault {
	fault := model.Error(code, message)
	fault.ProviderReason = source
	return fault
}

// This checks observed effects. A live route also needs pre-dispatch enforcement
// evidence because observing an event cannot undo a tool action.
func (p AGYPolicy) checkTool(step agyStep, sessions map[string]bool) bool {
	name, tool, children := step.ToolName, step.Tool, step.Subagent.Children
	if tool.Name != "" && tool.Name != name || (name != "invoke_subagent" && len(children) != 0) {
		return false
	}
	if name == "finish" || p.Profile == "restricted" {
		// Finish only returns the response for the already-owned session.
		return name == "finish" && step.Kind == "tool" && step.safeFinish()
	}
	if !slices.Contains(p.Tools, name) {
		return false
	}
	switch name {
	case "read_file":
		return p.Profile == model.TrustedLocalProfile && p.trustedFileCall(step, false)
	case "view_file", "list_dir", "grep_search", "find_by_name":
		target := tool.param("AbsolutePath", "DirectoryPath", "SearchPath")
		return target != "" && p.inScope(target)
	case "write_file", "edit_file", "replace_file":
		return p.Profile == model.TrustedLocalProfile && p.trustedFileCall(step, true)
	case "write_to_file", "replace_file_content", "multi_replace_file_content":
		target := tool.param("TargetFile", "AbsolutePath")
		if p.Profile == model.TrustedLocalProfile {
			return p.trustedFileCall(step, true)
		}
		return p.Profile == "implementation" && p.WriterIsolationVerified && p.inScope(target)
	case "run_command":
		return (p.Profile == "implementation" || p.Profile == "review") && p.WriterIsolationVerified &&
			slices.Contains(p.Commands, tool.param("CommandLine")) && tool.param("Cwd") == p.Root
	case "invoke_subagent":
		if p.NativeChildRole != "" {
			return p.scopedNativeChild(step, sessions)
		}
		if !p.ChildAndMessageScopeVerified || len(sessions) >= 2 {
			return false
		}
		if step.State == "ACTIVE" && len(children) == 0 {
			return true
		}
		if len(children) != 1 ||
			!model.ValidID(children[0].Conversation) || sessions[children[0].Conversation] || len(children[0].Workspaces) != 1 {
			return false
		}
		u, err := url.Parse(children[0].Workspaces[0])
		if err != nil || u.Scheme != "file" || u.Host != "" || u.Path != p.Root || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
		sessions[children[0].Conversation] = true
		return true
	case "send_message":
		return p.ChildAndMessageScopeVerified && sessions[tool.param("TargetConversationId", "TargetAgentId", "ConversationId", "conversation_id")]
	default:
		return false
	}
}

func (p AGYPolicy) scopedNativeChild(step agyStep, sessions map[string]bool) bool {
	return p.checkNativeChildStep(step, sessions) == nil
}

func (p AGYPolicy) checkNativeChildStep(step agyStep, sessions map[string]bool) *model.Fault {
	if step.Tool.Name != "" && step.Tool.Name != step.ToolName ||
		!slices.Contains(p.Tools, "invoke_subagent") || !p.ChildAndMessageScopeVerified {
		return agyProviderFault("PERMISSION_DENIED", "AGY_TOOL_PROFILE_DENIED", "AGY tool exceeded the execution profile")
	}
	if fault := step.Tool.checkWorkspaceInherit(); fault != nil {
		return fault
	}
	children := step.Subagent.Children
	if len(children) > 1 {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_MULTIPLE_CHILDREN", "AGY native child invocation reported multiple children")
	}
	if len(children) == 0 {
		if step.State != "ACTIVE" {
			return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_OWNERSHIP_MISSING", "AGY native child invocation completed without child metadata")
		}
		role := step.Tool.param("SubagentType", "AgentType", "TypeName", "subagent_type", "agent_type", "type_name", "agent", "name")
		if role != p.NativeChildRole {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_ROLE_INVALID", "AGY native child role did not match policy")
		}
		return nil
	}
	child := children[0]
	role := child.TypeName
	if role == "" {
		role = child.Role
	}
	if role != "" && role != p.NativeChildRole {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_ROLE_INVALID", "AGY native child role did not match policy")
	}
	if len(child.Workspaces) > 1 {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child reported multiple workspaces")
	}
	if len(child.Workspaces) == 1 {
		u, err := url.Parse(child.Workspaces[0])
		if err != nil || u.Scheme != "file" || u.Host != "" || u.Path != p.Root || u.RawQuery != "" || u.Fragment != "" {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_URI_DENIED", "AGY native child workspace did not match parent root")
		}
	}
	if step.State == "ACTIVE" {
		if child.Conversation == step.Session {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_IDENTITY_ALIAS", "AGY child session identity must be distinct from parent session")
		}
		if child.Conversation != "" && !model.ValidID(child.Conversation) {
			return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_ID_MISSING", "AGY native child conversation ID is invalid")
		}
		if role != "" && model.ValidID(child.Conversation) && len(child.Workspaces) == 1 {
			if len(sessions) >= 2 && !sessions[child.Conversation] {
				return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_MULTIPLE_CHILDREN", "AGY native child invocation exceeded single child session")
			}
			sessions[child.Conversation] = true
		}
		return nil
	}
	if role == "" {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_ROLE_INVALID", "AGY native child completed without a verified role")
	}
	if !model.ValidID(child.Conversation) {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_ID_MISSING", "AGY native child completed without a valid conversation ID")
	}
	if child.Conversation == step.Session {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_IDENTITY_ALIAS", "AGY child session identity must be distinct from parent session")
	}
	if len(child.Workspaces) != 1 {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_MISSING", "AGY native child completed without a verified workspace URI")
	}
	if len(sessions) >= 2 && !sessions[child.Conversation] {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_MULTIPLE_CHILDREN", "AGY native child invocation exceeded single child session")
	}
	sessions[child.Conversation] = true
	return nil
}

var agyPathKeys = []string{"TargetFile", "AbsolutePath", "FilePath", "Path", "path", "file_path",
	"absolute_path", "filePath", "absolutePath", "file", "target_file", "targetFile", "target_path", "targetPath",
	"filepath", "filename", "file_name", "relative_path", "relativePath", "paths", "file_paths", "filePaths", "files"}

func (p AGYPolicy) trustedFileCall(step agyStep, write bool) bool {
	raw := bytes.TrimSpace(step.Tool.RawParameters)
	if len(raw) != 0 && raw[0] == '"' {
		var decoded string
		if json.Unmarshal(raw, &decoded) != nil {
			return false
		}
		raw = []byte(decoded)
	}
	var fields map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &fields) != nil {
		return false
	}
	// The ACTIVE notification can precede argument assembly. A completed
	// call always needs an observed target; attempt permissions still apply.
	if len(fields) == 0 {
		return step.State == "ACTIVE"
	}
	var paths []string
	for _, key := range agyPathKeys {
		value, ok := fields[key]
		if !ok {
			continue
		}
		var path string
		if err := json.Unmarshal(value, &path); err == nil && path != "" {
			paths = append(paths, path)
			continue
		}
		var list []string
		if write || json.Unmarshal(value, &list) != nil || len(list) == 0 {
			return false
		}
		paths = append(paths, list...)
	}
	if len(paths) == 0 {
		return false
	}
	var target string
	for _, name := range paths {
		if strings.HasPrefix(name, "file://") {
			u, err := url.Parse(name)
			if err != nil || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
				return false
			}
			name = u.Path
		}
		if !p.inScope(name) {
			return false
		}
		if write {
			if filepath.IsAbs(name) {
				name, _ = model.Within(p.Root, name)
			}
			if target != "" && target != name || !slices.Contains(p.WritePaths, name) {
				return false
			}
			target = name
		}
	}
	return true
}

func agyParameterShape(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "missing"
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "non-object"
	}
	if len(fields) > 32 {
		return "object:many-keys"
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if slices.Contains(agyPathKeys, key) {
			keys = append(keys, key)
		} else {
			keys = append(keys, model.Hash([]byte(key))[:12])
		}
	}
	slices.Sort(keys)
	return "object:" + strings.Join(keys, ",")
}

// The pilot requests only the summary and patch strings in its output schema.
func agyFinishParametersAllowed(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, isString := key.(string)
		if err != nil || !isString || (name != "summary" && name != "patch") || seen[name] {
			return false
		}
		seen[name] = true
		value, err := dec.Token()
		if _, isString := value.(string); err != nil || !isString {
			return false
		}
	}
	end, err := dec.Token()
	return err == nil && end == json.Delim('}')
}

var agyWorkspaceKeys = []string{"WorkspaceMode", "Workspace", "workspaceMode", "workspace_mode", "workspace"}

type agyWorkspaceEntry struct {
	isString bool
	str      string
	compact  string
}

func (t agyTool) checkWorkspaceInherit() *model.Fault {
	raw := bytes.TrimSpace(t.RawParameters)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
	}
	var entries []agyWorkspaceEntry
	for dec.More() {
		keyTok, err := dec.Token()
		key, isKey := keyTok.(string)
		if err != nil || !isKey {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
		}
		var valRaw json.RawMessage
		if err := dec.Decode(&valRaw); err != nil {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
		}
		if !slices.Contains(agyWorkspaceKeys, key) {
			continue
		}
		trimmed := bytes.TrimSpace(valRaw)
		var valStr string
		if len(trimmed) > 0 && trimmed[0] == '"' && json.Unmarshal(trimmed, &valStr) == nil {
			entries = append(entries, agyWorkspaceEntry{isString: true, str: valStr})
		} else {
			var compacted bytes.Buffer
			if err := json.Compact(&compacted, trimmed); err != nil {
				return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
			}
			entries = append(entries, agyWorkspaceEntry{isString: false, compact: compacted.String()})
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
	}
	if _, err := dec.Token(); err != io.EOF {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child tool parameters were malformed")
	}
	if len(entries) == 0 {
		return nil
	}
	first := entries[0]
	for _, entry := range entries[1:] {
		if entry.isString != first.isString ||
			(entry.isString && entry.str != first.str) ||
			(!entry.isString && entry.compact != first.compact) {
			return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_CONFLICT", "AGY native child workspace parameters conflicted")
		}
	}
	if !first.isString || first.str == "" {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child workspace parameter was empty or invalid")
	}
	if first.str != "inherit" {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_WORKSPACE_INVALID", "AGY native child must inherit the parent workspace")
	}
	return nil
}

func (t agyTool) param(keys ...string) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(t.RawParameters, &fields) != nil {
		return ""
	}
	var value string
	for _, key := range keys {
		if field, ok := fields[key]; ok {
			var candidate string
			if json.Unmarshal(field, &candidate) != nil || candidate == "" || (value != "" && value != candidate) {
				return ""
			}
			value = candidate
		}
	}
	return value
}

type agyEvent struct {
	Event   string `json:"event"`
	Session string `json:"conversation_id"`
	Init    struct {
		CWD            string    `json:"cwd"`
		Model          string    `json:"model"`
		Agent          string    `json:"agent"`
		PermissionMode string    `json:"permission_mode"`
		Tools          *[]string `json:"tools"`
	} `json:"init"`
	Step   agyStep `json:"step_update"`
	Result struct {
		Session       string            `json:"conversation_id"`
		Status        string            `json:"status"`
		Response      string            `json:"response"`
		Error         string            `json:"error"`
		Structured    json.RawMessage   `json:"structured_output"`
		DeniedActions []json.RawMessage `json:"denied_actions"`
		Usage         *AGYUsage         `json:"usage"`
	} `json:"result"`
}

type agyStep struct {
	Index     *int    `json:"step_index"`
	Session   string  `json:"conversation_id"`
	Kind      string  `json:"step_type"`
	State     string  `json:"state"`
	TextDelta string  `json:"text_delta"`
	ToolName  string  `json:"tool_name"`
	Tool      agyTool `json:"tool_info"`
	Subagent  struct {
		Children []agyChild `json:"subagents"`
	} `json:"subagent_info"`
}

func (s agyStep) safeFinish() bool {
	return (s.ToolName == "" || s.ToolName == "finish") && (s.Tool.Name == "" || s.Tool.Name == "finish") &&
		len(s.Subagent.Children) == 0 && agyFinishParametersAllowed(s.Tool.RawParameters)
}

// Persist known protocol labels only. Tool arguments and provider text can
// contain sensitive data and do not belong in the attempt record.
func (s agyStep) rejectionLabel() string {
	switch s.ToolName {
	case "finish", "ask_permission", "ask_custom_permission", "ask_question",
		"send_message", "invoke_subagent", "view_file", "list_dir", "find_by_name", "grep_search",
		"run_command", "write_to_file", "replace_file_content", "multi_replace_file_content",
		"read_file", "write_file", "edit_file", "replace_file", "manage_task", "sed_file", "list_permissions", "list_resources", "read_resource", "call_mcp_tool",
		"define_subagent", "manage_subagents", "command_status", "run_workflow", "wait":
		return s.ToolName
	case "":
		switch s.Kind {
		case "user_input", "agent_response", "checkpoint", "finish", "system_message", "error_message", "unknown":
			return s.Kind
		}
	}
	return "other"
}

func (e agyEvent) describe() *model.AGYStreamEventEvidence {
	info := &model.AGYStreamEventEvidence{Event: "other"}
	switch e.Event {
	case "init":
		info.Event = "init"
	case "step_update":
		info.Event, info.Step = "step_update", e.Step.rejectionLabel()
		info.State = "other"
		switch e.Step.State {
		case "ACTIVE", "DONE", "ERROR", "DENIED":
			info.State = e.Step.State
		}
		info.HasToolParameters = len(e.Step.Tool.RawParameters) != 0
		info.HasToolOutput = len(e.Step.Tool.Output) != 0
		info.HasChildMetadata = len(e.Step.Subagent.Children) != 0
	case "result":
		info.Event = "result"
		info.HasUsage = e.Result.Usage != nil
		info.HasStructuredOutput = len(e.Result.Structured) != 0 && !bytes.Equal(e.Result.Structured, []byte("null"))
	}
	return info
}

type agyStreamState struct {
	childInvocation *int
	childInvokeDone bool
	nativeChild     *model.NativeChildEvidence
	childSession    string
	childText       strings.Builder
	result          AGYResult
	sessions        map[string]bool
	finished        bool
}

func (s *agyStreamState) accept(line []byte, expectedModel string, policy AGYPolicy, evidence *model.AGYRunEvidence) error {
	var e agyEvent
	err := json.Unmarshal(line, &e)
	if policy.NativeChildRole != "" && e.Event == "step_update" && e.Step.Kind == "subagent" &&
		e.Step.ToolName == "" && (e.Step.Tool.Name == "" || e.Step.Tool.Name == "invoke_subagent") {
		e.Step.ToolName = "invoke_subagent"
	}
	if policy.Profile == model.TrustedLocalProfile && e.Event == "step_update" && e.Step.Kind == "tool" && e.Step.ToolName == "" {
		e.Step.ToolName = e.Step.Tool.Name
	}
	if evidence != nil {
		if err == nil {
			evidence.LastEvent = e.describe()
			if policy.Profile == model.TrustedLocalProfile && e.Step.Kind == "tool" {
				evidence.LastEvent.ToolLabel = agyToolLabel(e.Step.ToolName)
				evidence.LastEvent.NestedToolLabel = agyToolLabel(e.Step.Tool.Name)
				evidence.LastEvent.ParameterShape = agyParameterShape(e.Step.Tool.RawParameters)
			}
		} else {
			evidence.LastEvent = &model.AGYStreamEventEvidence{Event: "malformed"}
		}
	}
	if s.result.Session == "" && (err != nil || e.Event != "init") {
		if code := agyFailure(e.Result.Error); e.Event == "result" && code != "INVALID_OUTPUT" {
			return agyProviderFault(code, "AGY_STARTUP_REJECTED", "AGY rejected startup")
		}
		return agyProviderFault("AGY_INIT_INVALID", "AGY_STARTUP_EVENT_INVALID", "AGY did not report a valid startup event")
	}
	if err != nil {
		return agyProviderFault("INVALID_OUTPUT", "AGY_EVENT_INVALID_JSON", "invalid AGY event JSON")
	}
	if s.finished {
		return agyProviderFault("INVALID_OUTPUT", "AGY_EVENT_AFTER_RESULT", "unexpected AGY event after result")
	}
	switch e.Event {
	case "init":
		if s.result.Session != "" || !model.ValidID(e.Session) || e.Init.Tools == nil || len(*e.Init.Tools) > 256 {
			return agyProviderFault("AGY_INIT_INVALID", "AGY_STARTUP_EVENT_INVALID", "AGY did not report a valid startup event")
		}
		if evidence != nil {
			if model.ValidID(e.Init.Model) {
				evidence.Model = e.Init.Model
			}
			if model.ValidID(e.Init.PermissionMode) {
				evidence.PermissionMode = e.Init.PermissionMode
			}
			// AGY reports its tool registry. Permission comes from the
			// selected agent and the observed actions within this attempt.
			for _, tool := range *e.Init.Tools {
				if model.ValidID(tool) {
					evidence.Tools = append(evidence.Tools, tool)
				}
			}
		}
		if e.Init.CWD != policy.Root || e.Init.Model != expectedModel || e.Init.PermissionMode != "request-review" ||
			policy.Agent != "" && e.Init.Agent != policy.Agent {
			return agyProviderFault("AGY_INIT_MISMATCH", "AGY_STARTUP_EVENT_MISMATCH", "AGY startup did not match the model, directory, agent, or permission mode")
		}
		if policy.NativeChildRole != "" && !slices.Contains(*e.Init.Tools, "invoke_subagent") {
			return model.Error("MODEL_UNAVAILABLE", "AGY did not advertise native child invocation")
		}
		s.sessions = map[string]bool{e.Session: true}
		s.result.Model, s.result.Session = e.Init.Model, e.Session
		if evidence != nil {
			evidence.StartupVerified = true
		}
	case "step_update":
		step := e.Step
		if !s.sessions[step.Session] ||
			(policy.NativeChildRole != "" && step.Session != s.result.Session && (s.nativeChild == nil || step.Session != s.childSession)) {
			if evidence != nil {
				evidence.RejectedStep = step.rejectionLabel()
			}
			return agyProviderFault("PERMISSION_DENIED", "AGY_UNOWNED_SESSION", "AGY step belongs to an unowned session")
		}
		if policy.NativeChildRole != "" && step.Session != s.result.Session &&
			(step.Kind == "tool" || step.Kind == "subagent") && step.ToolName != "finish" {
			return model.Error("PERMISSION_DENIED", "AGY child attempted an unauthorized tool")
		}
		if policy.NativeChildRole != "" && step.ToolName == "invoke_subagent" && step.State != "ERROR" && step.State != "DENIED" {
			if step.Session != s.result.Session || step.Index == nil || *step.Index < 0 ||
				s.childInvocation != nil && *s.childInvocation != *step.Index {
				return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_INVOCATION_SCOPE", "AGY native child invocation is not the single owned parent step")
			}
			s.childInvocation = step.Index
		}
		if policy.NativeChildRole != "" && step.ToolName == "invoke_subagent" && (step.State == "ERROR" || step.State == "DENIED") {
			if evidence != nil {
				evidence.RejectedStep = "invoke_subagent"
				evidence.LastEvent.ChildLink = policy.nativeChildLink(step)
			}
			message := step.TextDelta + " " + string(step.Tool.Output)
			if step.Tool.Error != nil {
				message += " " + step.Tool.Error.Type + " " + step.Tool.Error.Message
			}
			code, reason := agyNativeInvocationFailure(step.State, message)
			return agyProviderFault(code, reason, "AGY native child invocation failed")
		}
		if step.Tool.Error != nil {
			if evidence != nil {
				evidence.RejectedStep = step.rejectionLabel()
			}
			return agyProviderFault(agyFailure(step.Tool.Error.Type+" "+step.Tool.Error.Message), "AGY_TOOL_ERROR", "AGY tool reported an error")
		}
		switch step.Kind {
		case "user_input", "agent_response", "checkpoint", "system_message":
			if step.ToolName != "" || step.Tool.Name != "" || len(step.Tool.RawParameters) != 0 ||
				len(step.Tool.Output) != 0 || len(step.Subagent.Children) != 0 {
				return agyProviderFault("INVALID_OUTPUT", "AGY_STEP_UNEXPECTED_TOOL", "unexpected AGY tool payload")
			}
			if step.State == "ERROR" || step.State == "DENIED" {
				return agyProviderFault(agyFailure(step.TextDelta), "AGY_STEP_ERROR", "AGY reported a failed step")
			}
			if policy.NativeChildRole != "" && step.Session != s.result.Session && step.Kind == "agent_response" && step.State == "DONE" {
				if s.childText.Len()+len(step.TextDelta) > 16384 || model.ContainsSecret([]byte(step.TextDelta)) {
					return model.Error("INVALID_OUTPUT", "AGY child result is oversized or sensitive")
				}
				s.childText.WriteString(step.TextDelta)
			}
		case "finish":
			// AGY 1.5.3 emits a native finish step separately from tool steps.
			if (step.State != "ACTIVE" && step.State != "DONE") || !step.safeFinish() {
				if evidence != nil {
					evidence.RejectedStep = step.rejectionLabel()
				}
				return agyProviderFault("PERMISSION_DENIED", "AGY_FINISH_SCOPE_DENIED", "AGY finish carried an unsupported payload")
			}
			if step.State == "DONE" {
				if policy.NativeChildRole != "" && step.Session != s.result.Session {
					if err := s.finishChild(step); err != nil {
						if evidence != nil {
							evidence.RejectedStep = step.rejectionLabel()
						}
						return err
					}
				} else if evidence != nil && step.Session == s.result.Session {
					evidence.NativeFinishObserved = true
				}
			}
		case "error_message":
			return agyProviderFault(agyFailure(step.TextDelta), "AGY_STEP_ERROR", "AGY reported an error step")
		case "tool", "subagent":
			if step.State != "ACTIVE" && step.State != "DONE" {
				if evidence != nil {
					evidence.RejectedStep = step.rejectionLabel()
				}
				return agyProviderFault("PERMISSION_DENIED", "AGY_TOOL_PROFILE_DENIED", "AGY tool exceeded the execution profile")
			}
			if policy.NativeChildRole != "" && step.ToolName == "invoke_subagent" {
				if s.childInvokeDone {
					if evidence != nil {
						evidence.RejectedStep = "invoke_subagent"
					}
					return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_INVOCATION_DUPLICATE", "AGY native child invocation completed more than once")
				}
				if fault := policy.checkNativeChildStep(step, s.sessions); fault != nil {
					if evidence != nil {
						evidence.RejectedStep = "invoke_subagent"
					}
					return fault
				}
			} else if !policy.checkTool(step, s.sessions) {
				if evidence != nil {
					evidence.RejectedStep = step.rejectionLabel()
				}
				return agyProviderFault("PERMISSION_DENIED", "AGY_TOOL_PROFILE_DENIED", "AGY tool exceeded the execution profile")
			}
			if policy.NativeChildRole != "" && step.ToolName == "invoke_subagent" {
				if len(step.Subagent.Children) == 1 {
					child := step.Subagent.Children[0]
					if s.nativeChild == nil && child.Conversation != s.result.Session && s.sessions[child.Conversation] {
						s.childSession = child.Conversation
						s.nativeChild = &model.NativeChildEvidence{
							ParentSHA256: model.Hash([]byte(s.result.Session)),
							ChildSHA256:  model.Hash([]byte(child.Conversation)),
						}
						if evidence != nil {
							evidence.NativeChild = s.nativeChild
						}
					}
				}
				if step.State == "DONE" {
					s.childInvokeDone = true
				}
			}
			if step.State == "DONE" {
				if evidence != nil {
					if evidence.ObservedTools == nil {
						evidence.ObservedTools = map[string]int{}
					}
					evidence.ObservedTools[step.ToolName]++
				}
				if s.nativeChild != nil && step.ToolName == "send_message" {
					s.nativeChild.ScopedMessage = true
				}
				if policy.NativeChildRole != "" && step.ToolName == "finish" && step.Session != s.result.Session {
					if err := s.finishChild(step); err != nil {
						if evidence != nil {
							evidence.RejectedStep = step.rejectionLabel()
						}
						return err
					}
				}
			}
		default:
			return agyProviderFault("INVALID_OUTPUT", "AGY_STEP_UNSUPPORTED", "unknown AGY step")
		}
	case "result":
		if len(e.Result.DeniedActions) != 0 {
			return agyProviderFault("PERMISSION_DENIED", "AGY_TERMINAL_DENIED_ACTIONS", "AGY terminal result reported denied actions")
		}
		if e.Result.Session != s.result.Session || e.Result.Status != "SUCCESS" || e.Result.Error != "" ||
			(e.Result.Response == "" && (len(e.Result.Structured) == 0 || bytes.Equal(e.Result.Structured, []byte("null")))) {
			return agyProviderFault(agyFailure(e.Result.Error), "AGY_TERMINAL_REJECTED", "AGY did not emit a verified success")
		}
		if policy.NativeChildRole != "" {
			if s.nativeChild == nil || !s.childInvokeDone || !s.nativeChild.ChildFinished {
				return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_RESULT_UNVERIFIED", "AGY parent finished without an owned child terminal result")
			}
			parentSummary, ok := agyParentSummary(e.Result.Structured, e.Result.Response)
			if !ok || model.Hash([]byte(parentSummary)) != s.nativeChild.ResultSHA256 {
				return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_DIGEST_MISMATCH", "AGY parent summary did not match an owned child terminal result")
			}
		}
		s.finished = true
		s.result.Text, s.result.Structured = e.Result.Response, e.Result.Structured
		if e.Result.Usage != nil {
			s.result.Usage = *e.Result.Usage
		}
	default:
		return agyProviderFault("INVALID_OUTPUT", "AGY_EVENT_UNSUPPORTED", "unknown AGY event")
	}
	return nil
}

func (s *agyStreamState) finishChild(step agyStep) error {
	if s.nativeChild == nil {
		return agyProviderFault("PERMISSION_DENIED", "AGY_UNOWNED_SESSION", "AGY child finished without an owned invocation")
	}
	if s.nativeChild.ChildFinished {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_RESULT_UNVERIFIED", "AGY child emitted duplicate or conflicting terminal results")
	}
	summary := strings.TrimSpace(step.Tool.param("summary", "Summary"))
	if summary == "" {
		summary = strings.TrimSpace(s.childText.String())
	}
	if summary == "" {
		return nil
	}
	if len(summary) > 16384 || model.ContainsSecret([]byte(summary)) {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_RESULT_UNVERIFIED", "AGY child result is oversized or sensitive")
	}
	s.nativeChild.ChildFinished = true
	s.nativeChild.ResultSHA256 = model.Hash([]byte(summary))
	return nil
}

func agyParentSummary(structured json.RawMessage, response string) (string, bool) {
	payload := bytes.TrimSpace(structured)
	if len(payload) == 0 || bytes.Equal(payload, []byte("null")) {
		trimmed := strings.TrimSpace(response)
		if trimmed == "" {
			return "", false
		}
		if !strings.HasPrefix(trimmed, "{") {
			return trimmed, true
		}
		payload = []byte(trimmed)
	}
	var reply struct {
		Summary string `json:"summary"`
		Patch   string `json:"patch"`
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if dec.Decode(&reply) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(reply.Summary) == "" || reply.Patch != "" {
		return "", false
	}
	return strings.TrimSpace(reply.Summary), true
}

// AGYNativeChildAcceptance specifies the offline schema and correlation checks
// required for an AGY Headless native-child evidence record.
//
// Passing ValidateAGYNativeChildAcceptance verifies only evidence schema,
// parent/child ownership correlation, terminal child digest parity, and local
// cleanup; it does NOT assert live G-013 availability or lift the G-013 gate.
type AGYNativeChildAcceptance struct {
	Evidence           model.AGYRunEvidence
	ExpectedParentHash string
	ExpectedResultHash string
	CleanupVerified    bool
}

// ValidateAGYNativeChildAcceptance verifies that an AGY native-child evidence
// record proves parent/child ownership, a distinct provider-owned child ID,
// independent child terminal completion matching the expected result digest,
// preflight cost/quota verification, and attempt cleanup.
//
// Offline validation of synthetic evidence does NOT assert live G-013
// availability by itself; G-013 remains gated unless a live signed Headless
// run succeeds and passes cleanup.
func ValidateAGYNativeChildAcceptance(in AGYNativeChildAcceptance) error {
	if err := verifyAGYNativeChildEvidence(&in.Evidence, in.ExpectedParentHash, in.ExpectedResultHash); err != nil {
		return err
	}
	if !in.CleanupVerified {
		return agyProviderFault("CLEANUP_UNVERIFIED", "AGY_CHILD_CLEANUP_UNVERIFIED", "AGY native child acceptance requires verified attempt cleanup")
	}
	return nil
}

func validAGYUsage(input, output, total int64) bool {
	return total > 0 && input >= 0 && output >= 0 && input <= total-output
}

func verifyAGYNativeChildEvidence(ev *model.AGYRunEvidence, expectedParentHash, expectedResultHash string) error {
	if ev == nil {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_RESULT_UNVERIFIED", "AGY run evidence is missing")
	}
	if ev.Profile != "native_child" {
		return agyProviderFault("POLICY_DENIED", "AGY_CHILD_PROFILE_INVALID", "AGY native child evidence requires native_child profile")
	}
	if ev.Model != agySyntheticModel {
		return agyProviderFault("MODEL_UNVERIFIED", "AGY_CHILD_MODEL_UNVERIFIED", "AGY native child evidence requires the pinned synthetic model")
	}
	if ev.PermissionMode != "request-review" {
		return agyProviderFault("POLICY_DENIED", "AGY_CHILD_PERMISSION_MODE_INVALID", "AGY native child evidence requires request-review permission mode")
	}
	if ev.Cost == nil || ev.Cost.Policy != "SUBSCRIPTION_ONLY" || ev.Cost.Status != "DOCUMENTED_COST_PROTECTION" || ev.Cost.Documented != "VERIFIED" || !ev.SubscriptionQuotaVerified {
		return agyProviderFault("ZERO_COST_UNVERIFIED", "AGY_CHILD_COST_UNVERIFIED", "AGY native child evidence requires verified subscription quota and cost protection")
	}
	if !ev.StartupVerified || !ev.PromptSent || !ev.TerminalVerified || !validAGYUsage(ev.InputTokens, ev.OutputTokens, ev.TotalTokens) {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_TERMINAL_UNVERIFIED", "AGY native child evidence requires verified startup, prompt, terminal event, and token usage")
	}
	if ev.RejectedStep != "" {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_REJECTED_STEP", "AGY native child evidence recorded a rejected step")
	}
	if ev.NativeChild == nil {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_OWNERSHIP_MISSING", "AGY native child evidence is missing child ownership metadata")
	}
	if !isSHA256Hex(ev.NativeChild.ParentSHA256) || !isSHA256Hex(expectedParentHash) || ev.NativeChild.ParentSHA256 != expectedParentHash {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_PARENT_OWNERSHIP_INVALID", "AGY parent session ownership digest is missing or mismatched")
	}
	if !isSHA256Hex(ev.NativeChild.ChildSHA256) {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_ID_MISSING", "AGY provider-owned child session digest is missing or invalid")
	}
	if ev.NativeChild.ChildSHA256 == ev.NativeChild.ParentSHA256 {
		return agyProviderFault("PERMISSION_DENIED", "AGY_CHILD_IDENTITY_ALIAS", "AGY child session identity must be distinct from parent session")
	}
	if ev.ObservedTools["invoke_subagent"] != 1 {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_INVOCATION_COUNT_INVALID", "AGY parent did not record exactly one completed invoke_subagent tool step")
	}
	if !ev.NativeChild.ChildFinished {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_RESULT_UNVERIFIED", "AGY native child did not record terminal completion")
	}
	if !isSHA256Hex(expectedResultHash) || !isSHA256Hex(ev.NativeChild.ResultSHA256) || ev.NativeChild.ResultSHA256 != expectedResultHash {
		return agyProviderFault("INVALID_OUTPUT", "AGY_CHILD_DIGEST_MISMATCH", "AGY native child result digest did not match expected output")
	}
	return nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func ParseAGY(stdout, stderr []byte, expectedModel string, policy AGYPolicy) (AGYResult, error) {
	var stream agyStreamState
	if code := agyFailure(string(stderr)); code != "INVALID_OUTPUT" {
		return stream.result, agyProviderFault(code, "AGY_STDERR_REJECTED", "AGY reported a rejected operation")
	}
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(make([]byte, 4096), execution.MaxArtifact)
	for scanner.Scan() {
		if err := stream.accept(scanner.Bytes(), expectedModel, policy, nil); err != nil {
			return stream.result, err
		}
	}
	if scanner.Err() != nil || !stream.finished {
		return stream.result, agyProviderFault("INVALID_OUTPUT", "AGY_TERMINAL_MISSING", "AGY terminal event missing")
	}
	return stream.result, nil
}

// Tool labels are protocol identifiers. Keep opaque labels as hashes and
// exclude all tool parameters and outputs from persisted diagnostics.
func agyToolLabel(name string) string {
	if name == "" {
		return "missing"
	}
	if label := (agyStep{ToolName: name}).rejectionLabel(); label != "other" {
		return label
	}
	return model.Hash([]byte(name))
}
