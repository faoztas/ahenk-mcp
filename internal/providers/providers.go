// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

type Registry struct {
	openCodeBinaries []openCodeBinary
	RefreshOpenCode  func(context.Context) ([]model.Capability, error)
	Candidates       []model.Capability
	agy              model.ProviderConfig
	codex            model.ProviderConfig
	claude           model.ProviderConfig
	cliPaths         map[string]string
}

var defaultCodexModels = []string{
	"gpt-6.1-sol",
	"gpt-6.1-terra",
	"gpt-6-astra",
	"gpt-6-luna",
}

var defaultClaudeModels = []string{
	"claude-opus-5-5",
	"claude-sonnet-5-5",
}

func New(c model.Config) Registry {
	r := Registry{Candidates: []model.Capability{
		{Provider: "agy", Status: "unverified", Reason: "ZERO_COST_UNVERIFIED", Mode: "headless", Speed: "fast",
			Cost: agyUnverifiedCost(), Profiles: agyProfiles()},
		{Provider: "opencode", Status: "unverified", Reason: "PERMISSION_AND_FREE_MODEL_SMOKE_REQUIRED", Mode: "tool_free", Speed: "fast"},
		{Provider: "copilot", Status: "disabled", Reason: "CLAUDE_ONLY_UNAVAILABLE"},
	}}
	for _, m := range defaultCodexModels {
		r.Candidates = append(r.Candidates, model.Capability{
			Provider: "codex",
			Model:    m,
			Status:   "disabled",
			Reason:   "BINARY_UNAVAILABLE",
			Mode:     "cli",
			Speed:    "fast",
		})
	}
	for _, m := range defaultClaudeModels {
		r.Candidates = append(r.Candidates, model.Capability{
			Provider: "claude",
			Model:    m,
			Status:   "disabled",
			Reason:   "BINARY_UNAVAILABLE",
			Mode:     "cli",
			Speed:    "fast",
		})
	}
	for _, p := range c.Providers {
		i := slices.IndexFunc(r.Candidates, func(m model.Capability) bool { return m.Provider == p.ID })
		if i < 0 || p.ID == "copilot" {
			continue
		}
		if p.ID == "codex" || p.ID == "claude" {
			r.configureCLI(p)
			continue
		}
		if p.ID == "opencode" {
			candidate := openCodeCapability(p)
			if (candidate.Status == "available" || candidate.Reason == "OPENCODE_CURRENT_CATALOG_REQUIRED") && !slices.ContainsFunc(r.openCodeBinaries, func(b openCodeBinary) bool { return b.path == p.Path }) {
				r.openCodeBinaries = append(r.openCodeBinaries, openCodeBinary{p.Path, candidate.Fingerprint, candidate.BinaryVersion})
			}
			match := slices.IndexFunc(r.Candidates, func(other model.Capability) bool {
				return other.Provider == candidate.Provider && other.Model == candidate.Model &&
					model.OpenCodeTransportID(other.OpenCodeTransport) == model.OpenCodeTransportID(candidate.OpenCodeTransport)
			})
			switch {
			case match >= 0:
				if r.Candidates[match].Status != "available" {
					r.Candidates[match] = candidate
				}
			case r.Candidates[i].Model == "":
				r.Candidates[i] = candidate
			default:
				r.Candidates = append(r.Candidates, candidate)
			}
			continue
		}
		m := &r.Candidates[i]
		*m = model.Capability{Provider: "agy", Status: "unverified", Mode: "headless", Speed: "fast", Reason: "ZERO_COST_UNVERIFIED", Profiles: agyProfiles(), Cost: agyUnverifiedCost()}
		r.agy = model.ProviderConfig{}
		m.Model = p.Model
		if p.Speed != "" {
			m.Speed = p.Speed
		} else if m.Speed == "" {
			m.Speed = "fast"
		}
		m.AttestedAccount = p.AttestedAccount
		m.AttestedAccountSHA256 = p.AttestedAccountSHA256
		if p.Path == "" {
			continue
		}
		fp, err := Fingerprint(p.Path)
		if err != nil {
			m.Reason = "BINARY_UNAVAILABLE"
			continue
		}
		m.Fingerprint = fp
		if p.ExpectedBinarySHA256 != "" && p.ExpectedBinarySHA256 != fp {
			m.Reason = "BINARY_CHANGED"
			continue
		}
		if p.ID == "agy" && p.EnableSynthetic && AGYWorkerIdentityMatches(p.Model, fp) {
			// Bind this registry to the observed executable, including unpinned configurations.
			p.ExpectedBinarySHA256 = fp
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := verifyAGY(ctx, p)
			if err == nil {
				m.BinaryVersion = observedBinaryVersion(ctx, p.Path)
				err = verifyCLIBinary(p.Path, fp)
			}
			cancel()
			if err != nil {
				m.Reason = "BINARY_UNVERIFIED"
				continue
			}
			r.agy = p
			m.Status = "available"
			m.Reason = "AGY_SYNTHETIC_PREFLIGHT_REQUIRED"
			m.Profiles[0].Status, m.Profiles[0].Reason = "preflight_required", "AGY_AGENT_AND_PERMISSION_CHECK_AT_DISPATCH"
			profiles := []int{1}
			if agyTrustedProfile(p.Model, fp) {
				m.Profiles[4].Status = "preflight_required"
			}
			if AGYIdentityMatches(p.Model, fp) {
				profiles = append(profiles, 2)
			}
			for _, i := range profiles {
				m.Profiles[i].Status, m.Profiles[i].Reason = "preflight_required", "SCOPED_SNAPSHOT_ONLY"
			}
		}
	}
	if r.codex.Path == "" {
		hasExplicitCodex := slices.ContainsFunc(c.Providers, func(p model.ProviderConfig) bool { return p.ID == "codex" })
		if !hasExplicitCodex {
			if lp, err := exec.LookPath("codex"); err == nil {
				canonicalPath := lp
				if abs, err := filepath.Abs(canonicalPath); err == nil {
					if real, err := filepath.EvalSymlinks(abs); err == nil && filepath.IsAbs(real) {
						canonicalPath = real
					}
				}
				if fp, err := Fingerprint(canonicalPath); err == nil {
					r.codex = model.ProviderConfig{ID: "codex", Path: canonicalPath}
					for idx := range r.Candidates {
						if r.Candidates[idx].Provider == "codex" {
							r.Candidates[idx].Status = "available"
							r.Candidates[idx].Reason = "CODEX_CLI_AVAILABLE"
							r.Candidates[idx].Fingerprint = fp
						}
					}
				}
			}
		}
	}
	if r.claude.Path == "" {
		hasExplicitClaude := slices.ContainsFunc(c.Providers, func(p model.ProviderConfig) bool { return p.ID == "claude" })
		if !hasExplicitClaude {
			if lp, err := exec.LookPath("claude"); err == nil {
				canonicalPath := lp
				if abs, err := filepath.Abs(canonicalPath); err == nil {
					if real, err := filepath.EvalSymlinks(abs); err == nil && filepath.IsAbs(real) {
						canonicalPath = real
					}
				}
				if fp, err := Fingerprint(canonicalPath); err == nil {
					r.claude = model.ProviderConfig{ID: "claude", Path: canonicalPath}
					for idx := range r.Candidates {
						if r.Candidates[idx].Provider == "claude" {
							r.Candidates[idx].Status = "available"
							r.Candidates[idx].Reason = "CLAUDE_CLI_AVAILABLE"
							r.Candidates[idx].Fingerprint = fp
						}
					}
				}
			}
		}
	}
	if len(r.openCodeBinaries) > 0 {
		cfg := slices.Clone(c.Providers)
		binaries := r.openCodeBinaries
		r.RefreshOpenCode = func(ctx context.Context) ([]model.Capability, error) {
			var rows []model.Capability
			for _, b := range binaries {
				candidates, err := refreshOpenCode(ctx, b, cfg)
				if err != nil {
					return nil, err
				}
				rows = append(rows, candidates...)
			}
			return rows, nil
		}
	}
	r.addAuditedModels(c.ModelAudit, time.Now().UTC())
	for i := range r.Candidates {
		c := &r.Candidates[i]
		if c.Status != "available" {
			continue
		}
		c.Quality = []model.QualityEvidence{{Role: "inference", Tier: 1, Source: "SCOPED_ROUTE_PREFLIGHT"}}
		if c.AuditValidUntil != nil {
			c.Quality[0].Source = "LIVE_SYNTHETIC_INFERENCE"
		}
		if c.Provider == "agy" && c.Model == agySyntheticModel && c.Fingerprint == agy154Fingerprint {
			c.Quality = append(c.Quality, model.QualityEvidence{Role: "implementation", Tier: 2, Source: "LIVE_G017_DETERMINISTIC_CHECK", EvidenceSHA256: "385580c7659f00165d713a731e8c57133880700f68088713d10457d0faeb5080"})
			for _, role := range []string{"architecture", "planning", "reasoning", "research"} {
				c.Quality = append(c.Quality, model.QualityEvidence{Role: role, Tier: 1, Source: "LIVE_DETERMINISTIC_ROLE_CALIBRATION",
					EvidenceSHA256: "49b14ff7654bbec0f6df36bfc577b3193b0c109db7baaa29c50632a1af142cab"})
			}
		}
		if c.Provider == "agy" && AGYIdentityMatches(c.Model, c.Fingerprint) {
			c.Quality = append(c.Quality, model.QualityEvidence{Role: "implementation", Tier: 2, Source: "LIVE_M2A_DETERMINISTIC_CHECK"},
				model.QualityEvidence{Role: "review", Tier: 2, Source: "LIVE_M2A_INDEPENDENT_REVIEW"})
		}
		if c.Provider == "opencode" {
			c.OpenCodeEndpoint = model.OpenCodeFreeEndpoint
			c.Cost = &model.CostEvidence{Policy: "FREE_ONLY", Status: "CATALOG_PREFLIGHT_REQUIRED", Account: model.OpenCodeAnonymous}
			c.Quality = openCodeQuality(*c)
		}
		if c.Provider == "codex" || c.Provider == "claude" {
			for _, role := range []string{"implementation", "review", "planning", "architecture", "reasoning", "research"} {
				c.Quality = append(c.Quality, model.QualityEvidence{Role: role, Tier: 2, Source: "CLI_RUNNER"})
			}
		}
		if c.Provider == "agy" && c.Cost == nil {
			c.Cost = agyUnverifiedCost()
		}
	}
	if c.EnableFixture {
		selfFP := execution.SelfBinarySHA256()
		for _, p := range []string{"fixture-a", "fixture-b", "fixture-c"} {
			candidate := model.Capability{Provider: p, Model: "synthetic", Status: "available", Mode: "fixture", Speed: "fixture", Fingerprint: selfFP}
			for _, cfgP := range c.Providers {
				if cfgP.ID == p {
					candidate.AttestedAccount = cfgP.AttestedAccount
					candidate.AttestedAccountSHA256 = cfgP.AttestedAccountSHA256
					break
				}
			}
			r.Candidates = append(r.Candidates, candidate)
		}
	}
	return r
}

func (r *Registry) configureCLI(p model.ProviderConfig) {
	provider := p.ID
	availReason := "CODEX_CLI_AVAILABLE"
	cfgRef := &r.codex
	defaults := defaultCodexModels
	if provider == "claude" {
		availReason = "CLAUDE_CLI_AVAILABLE"
		cfgRef = &r.claude
		defaults = defaultClaudeModels
	}

	canonicalPath := p.Path
	if canonicalPath == "" {
		canonicalPath = cfgRef.Path
	}
	if canonicalPath == "" {
		if lp, err := exec.LookPath(provider); err == nil {
			canonicalPath = lp
		}
	}
	if canonicalPath != "" {
		if abs, err := filepath.Abs(canonicalPath); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil && filepath.IsAbs(real) {
				canonicalPath = real
			}
		}
	}

	speed := p.Speed
	if speed == "" {
		speed = "fast"
	}

	fp, err := Fingerprint(canonicalPath)
	if err != nil || p.ExpectedBinarySHA256 != "" && p.ExpectedBinarySHA256 != fp {
		reason := "BINARY_UNAVAILABLE"
		if err == nil {
			reason = "BINARY_CHANGED"
		}
		seen := false
		for i := range r.Candidates {
			c := &r.Candidates[i]
			if c.Provider != provider || (p.Model != "" && c.Model != p.Model) || (p.Model == "" && r.cliPaths[provider+"\x00"+c.Model] != "") {
				continue
			}
			c.Status, c.Reason, c.Fingerprint = "disabled", reason, fp
			c.AttestedAccount, c.AttestedAccountSHA256 = "", ""
			seen = true
		}
		if !seen && p.Model != "" {
			r.Candidates = append(r.Candidates, model.Capability{Provider: provider, Model: p.Model, Mode: "cli", Status: "disabled", Reason: reason, Fingerprint: fp, Speed: speed})
		}
		return
	}

	if cfgRef.Path == "" {
		*cfgRef = p
		cfgRef.Path = canonicalPath
	}
	if p.Model != "" {
		if r.cliPaths == nil {
			r.cliPaths = make(map[string]string)
		}
		r.cliPaths[provider+"\x00"+p.Model] = canonicalPath
	}

	for idx := range r.Candidates {
		if r.Candidates[idx].Provider != provider || !slices.Contains(defaults, r.Candidates[idx].Model) {
			continue
		}
		if r.Candidates[idx].Status != "available" && r.Candidates[idx].Reason != "BINARY_CHANGED" {
			r.Candidates[idx].Status = "available"
			r.Candidates[idx].Reason = availReason
			r.Candidates[idx].Fingerprint = fp
			if r.Candidates[idx].Speed == "" {
				r.Candidates[idx].Speed = "fast"
			}
		}
		if p.Model == "" && p.Speed != "" {
			r.Candidates[idx].Speed = p.Speed
		}
	}

	if p.Model != "" {
		if match := slices.IndexFunc(r.Candidates, func(other model.Capability) bool {
			return other.Provider == provider && other.Model == p.Model
		}); match >= 0 {
			r.Candidates[match].Status = "available"
			r.Candidates[match].Reason = availReason
			r.Candidates[match].Fingerprint = fp
			if p.Speed != "" {
				r.Candidates[match].Speed = p.Speed
			} else if r.Candidates[match].Speed == "" {
				r.Candidates[match].Speed = "fast"
			}
		} else {
			r.Candidates = append(r.Candidates, model.Capability{
				Provider:    provider,
				Model:       p.Model,
				Status:      "available",
				Reason:      availReason,
				Fingerprint: fp,
				Mode:        "cli",
				Speed:       speed,
			})
		}
	}
	// An account observation belongs to the configured worker. A provider-wide
	// default must not overwrite a model-specific worker's attestation.
	for i := range r.Candidates {
		candidate := &r.Candidates[i]
		if candidate.Provider != provider || candidate.Fingerprint != fp || r.cliPath(provider, candidate.Model) != canonicalPath {
			continue
		}
		if p.Model != "" && candidate.Model != p.Model || p.Model == "" && r.cliPaths[provider+"\x00"+candidate.Model] != "" {
			continue
		}
		candidate.AttestedAccount, candidate.AttestedAccountSHA256 = p.AttestedAccount, p.AttestedAccountSHA256
	}
}

func (r Registry) cliPath(provider, modelID string) string {
	if modelID != "" && r.cliPaths != nil {
		if p := r.cliPaths[provider+"\x00"+modelID]; p != "" {
			return p
		}
	}
	if provider == "codex" {
		return r.codex.Path
	}
	return r.claude.Path
}

func openCodeCapability(p model.ProviderConfig) model.Capability {
	speed := p.Speed
	if speed == "" {
		speed = "fast"
	}
	c := model.Capability{Provider: "opencode", Model: p.Model, OpenCodeAccount: model.OpenCodeAnonymous, Speed: speed, Status: "unverified",
		OpenCodeTransport: p.OpenCodeTransport, Reason: "PERMISSION_AND_FREE_MODEL_SMOKE_REQUIRED", Mode: "tool_free",
		AttestedAccount: p.AttestedAccount, AttestedAccountSHA256: p.AttestedAccountSHA256}
	if p.AttestedAccount != "" {
		c.OpenCodeAccount = p.AttestedAccount
	}
	if p.Path == "" {
		return c
	}
	fp, err := Fingerprint(p.Path)
	if err != nil {
		c.Reason = "BINARY_UNAVAILABLE"
		return c
	}
	c.Fingerprint = fp
	if p.ExpectedBinarySHA256 != "" && p.ExpectedBinarySHA256 != fp {
		c.Reason = "BINARY_CHANGED"
		return c
	}
	if !p.EnableSynthetic {
		return c
	}
	legacy := fp == openCodeFingerprint && OpenCodeIdentityMatches(p.Model, fp) && openCodeTransportMatches(p.Model, p.OpenCodeTransport)
	if currentConfig(p) || legacy {
		c.BinaryVersion = observedBinaryVersion(context.Background(), p.Path)
		if err := verifyCLIBinary(p.Path, fp); err != nil {
			c.Reason = "BINARY_CHANGED"
			return c
		}
		c.Reason = "OPENCODE_CURRENT_CATALOG_REQUIRED"
		if legacy {
			c.Status = "available"
			c.Reason = "SYNTHETIC_READ_ONLY_PRICE_CHECK_AT_DISPATCH"
		}
	} else {
		c.Reason = "OPENCODE_TRANSPORT_UNVERIFIED"
	}
	return c
}

// Fingerprint is an L0 observation. It grants no execution capability.
func Fingerprint(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || real != filepath.Clean(path) {
		return "", errors.New("binary path must be canonical")
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	owner := st.Sys().(*syscall.Stat_t).Uid
	if owner != 0 && owner != uint32(os.Geteuid()) || st.Mode().Perm()&0022 != 0 || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || st.Size() > 512<<20 {
		return "", errors.New("not a bounded executable file")
	}
	h, err := hashReader(f)
	if err != nil {
		return "", err
	}
	after, err := os.Stat(real)
	if err != nil || !os.SameFile(st, after) || st.ModTime() != after.ModTime() || st.Size() != after.Size() || st.Mode() != after.Mode() || owner != after.Sys().(*syscall.Stat_t).Uid {
		return "", errors.New("binary changed during inspection")
	}
	return h, nil
}

func Estimate(c model.Capability, t model.Task) time.Duration {
	var secs int
	switch {
	case c.Speed == "fixture":
		secs = 5
		if t.Objective == "fixture:slow" {
			secs = 25
		} else if slices.ContainsFunc(t.Acceptance, func(ch model.Check) bool { return ch.CheckID != "" }) {
			secs = 90
		} else if t.ExecutionProfile == "implementation" {
			// The synthetic writer prepares and verifies a private Git worktree.
			secs = 25
		}
	case t.Risk == "critical":
		secs = 480
	case t.Priority == "background" && c.Speed == "slow":
		secs = 420
	case t.Priority == "background":
		secs = 240
	case c.Speed == "slow":
		secs = 240
	case c.Speed == "fast" && t.Mode == "read_only":
		secs = 60
	case c.Speed == "fast":
		secs = 90
	default:
		secs = 180
	}
	return time.Duration(secs) * time.Second
}

func Budget(now, deadline time.Time, t model.Task, estimate time.Duration) (time.Duration, bool) {
	reserve := 20 * time.Second
	if t.Risk == "critical" {
		reserve = 65 * time.Second
	}
	left := deadline.Sub(now) - reserve
	if left < estimate {
		return 0, false
	}
	return min(left, estimate+estimate/4), true
}

func AllowsTrustedLocal(c model.Capability) bool {
	if c.Status != "available" {
		return false
	}
	switch c.Provider {
	case "codex", "claude":
		return true
	case "agy":
		return c.AuditValidUntil == nil && agyTrustedProfile(c.Model, c.Fingerprint)
	case "opencode":
		return c.OpenCodeTransport == model.OpenCodeNativeReadAsk && c.Model == openCodeNativeModel && c.Fingerprint == openCodeFingerprint &&
			OpenCodeIdentityMatches(c.Model, c.Fingerprint)
	default:
		return false
	}
}

func (r Registry) RunTrustedLocal(ctx context.Context, dir, work string, c model.Capability, t model.Task, writePaths []string) (execution.FixtureInput, error) {
	if !AllowsTrustedLocal(c) || t.ExecutionProfile != model.TrustedLocalProfile || t.Mode != "patch" ||
		t.DataClass != "synthetic" || len(writePaths) == 0 {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "invalid trusted-local provider or task")
	}
	switch c.Provider {
	case "codex", "claude":
		paths := t.AllowedPaths
		if len(paths) == 0 {
			paths = writePaths
		}
		if err := execution.ValidateTrustedCLIContents(work, paths); err != nil {
			return execution.FixtureInput{}, err
		}
		return r.runScopedCLI(ctx, dir, work, c, t, nil, writePaths, nil, SandboxModeWorkspaceWrite)
	case "agy":
		if err := r.checkAGYSelection(c); err != nil {
			return execution.FixtureInput{}, err
		}
		// Non-CLI provider: agy encodes effort in the model slug (e.g. -low/-medium/-high) and takes no separate effort flag.
		return superviseAGY(ctx, dir, agyRequest{Config: r.agy, Task: t, Worktree: work, WritePaths: writePaths})
	default:
		// Non-CLI provider (opencode): tool-free/native JSON transport has no reasoning-effort parameter.
		return runOpenCodeTrusted(ctx, dir, work, r.openCodeBinary(c), c, t, writePaths)
	}
}

func AllowsNativeChild(c model.Capability, t model.Task) bool {
	return !t.NativeChild || !t.NativeChildBackground && c.Provider == "agy" && AGYIdentityMatches(c.Model, c.Fingerprint) ||
		c.Provider == "opencode" && c.OpenCodeTransport == model.OpenCodeNativeReadAsk && c.Fingerprint == openCodeFingerprint && OpenCodeIdentityMatches(c.Model, c.Fingerprint)
}

func AllowsContinuation(c model.Capability, t model.Task) bool {
	return t.FollowUp == "" || c.Provider == "agy" && AGYIdentityMatches(c.Model, c.Fingerprint) || c.Provider == "opencode" && c.OpenCodeTransport == model.OpenCodeNativeReadAsk && c.Fingerprint == openCodeFingerprint
}

func (r Registry) checkAGYSelection(c model.Capability) error {
	if !model.ValidSHA256(c.Fingerprint) || r.agy.ExpectedBinarySHA256 != c.Fingerprint {
		return model.Error("BINARY_CHANGED", "AGY selection differs from the discovered executable")
	}
	if c.AuditValidUntil == nil && c.Model != r.agy.Model {
		return model.Error("MODEL_UNVERIFIED", "AGY selection differs from the configured model")
	}
	return nil
}

func (r Registry) openCodeBinary(c model.Capability) openCodeBinary {
	for _, b := range r.openCodeBinaries {
		if b.fingerprint == c.Fingerprint {
			return b
		}
	}
	return openCodeBinary{}
}

// RunPrivate accepts only the exact audited routes approved by the local operator.
func (r Registry) RunPrivate(ctx context.Context, dir string, c model.Capability, t model.Task, files map[string]string, handoffs []model.Handoff, grant *model.PrivateSourcePolicy) (execution.FixtureInput, error) {
	if c.Status != "available" {
		return execution.FixtureInput{}, model.GateError("PRIVATE_SOURCE_ROUTE_DENIED", "PROVIDER_UNAVAILABLE", "provider is not available for private source execution", "verify_provider_availability")
	}
	if ok, gate := grant.RouteDecision(c, t, time.Now()); !ok {
		return execution.FixtureInput{}, model.GateError("PRIVATE_SOURCE_ROUTE_DENIED", gate, "no active private source grant for this route", "verify_private_source_route_and_account_attestation")
	}
	if fault := grant.CheckRequest(t, time.Now()); fault != nil {
		return execution.FixtureInput{}, fault
	}
	if fault := grant.CheckContext(t.AllowedPaths, files); fault != nil {
		return execution.FixtureInput{}, fault
	}
	ctx, cancel := context.WithDeadline(ctx, grant.ExpiresAt)
	defer cancel()
	if c.Mode == "fixture" {
		return r.runFixture(ctx, dir, c, t, files, handoffs)
	}
	if c.Provider != "opencode" || c.Mode != "tool_free" || !OpenCodeIdentityMatches(c.Model, c.Fingerprint) || !openCodeTransportMatches(c.Model, c.OpenCodeTransport) {
		return execution.FixtureInput{}, model.GateError("PRIVATE_SOURCE_ROUTE_DENIED", "BINARY_CHANGED", "OpenCode private route did not match the approved worker", "reverify_opencode_binary_sha256")
	}
	return runOpenCode(ctx, dir, r.openCodeBinary(c), c, t, files, handoffs, grant)
}

func (r Registry) Run(ctx context.Context, dir string, c model.Capability, t model.Task, contextFiles map[string]string, handoffs []model.Handoff) (execution.FixtureInput, error) {
	return r.RunInWorkspace(ctx, dir, dir, c, t, contextFiles, handoffs, nil)
}

// UsesFixtureHarness selects an explicit, deterministic synthetic worker.
func UsesFixtureHarness(c model.Capability, t model.Task) bool {
	return c.Provider == "fixture-a" && c.Mode == "fixture" && c.Model == "synthetic" && c.Status == "available" &&
		t.PreferredProvider == c.Provider && t.DataClass == "synthetic" && t.ExecutionProfile == "implementation" &&
		t.Mode == "patch" && t.Objective == "fixture:harness"
}

// RunInWorkspace keeps the scheduler lease in dir while native CLI edits run in work.
func (r Registry) RunInWorkspace(ctx context.Context, dir, work string, c model.Capability, t model.Task, contextFiles map[string]string, handoffs []model.Handoff, endpoint *execution.FixtureHarness) (execution.FixtureInput, error) {
	if (endpoint != nil) != UsesFixtureHarness(c, t) || (endpoint != nil && len(handoffs) != 0) {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "fixture harness requires a standalone synthetic implementation")
	}
	if t.DataClass == model.PrivateSourceData {
		return execution.FixtureInput{}, model.Error("PRIVATE_SOURCE_ROUTE_DENIED", "private source requires an operator grant")
	}
	if !AllowsNativeChild(c, t) || !AllowsContinuation(c, t) || (t.FollowUp != "" || t.NativeChild) && len(handoffs) != 0 {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "continuation requires an owned native read-only session")
	}
	if t.ExecutionProfile == model.TrustedLocalProfile {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "trusted-local requires a private worktree")
	}
	if c.AuditValidUntil != nil && (!AuditRouteAllows(c, t, time.Now().UTC()) || len(handoffs) != 0) {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "model audit admits synthetic read-only work only")
	}
	if len(handoffs) != 0 && !AllowsHandoff(c, t) {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "provider is not approved for this handoff")
	}
	if (c.Provider == "codex" || c.Provider == "claude") && c.Status == "available" {
		sb := SandboxModeWorkspaceWrite
		if t.Mode == "read_only" || t.Mode == "analysis" || t.Mode == "review" {
			sb = SandboxModeReadOnly
		}
		return r.runScopedCLI(ctx, dir, work, c, t, contextFiles, nil, handoffs, sb)
	}
	// Non-CLI providers below do not take a separate reasoning-effort parameter:
	// - agy encodes effort in the model slug itself (e.g. -low/-medium/-high).
	// - opencode runs over an anonymous HTTP/JSON transport without effort controls.
	// - fixture is an offline deterministic test adapter.
	if c.Provider == "agy" {
		if c.Status != "available" || !r.agy.EnableSynthetic {
			return execution.FixtureInput{}, model.Error("ZERO_COST_UNVERIFIED", "AGY synthetic preflight is unavailable")
		}
		if err := r.checkAGYSelection(c); err != nil {
			return execution.FixtureInput{}, err
		}
		if !AllowsAGYProfile(c, t) {
			return execution.FixtureInput{}, model.Error("AGY_PROFILE_UNVERIFIED", "AGY task requires an unverified profile")
		}
		if c.AuditValidUntil != nil {
			cfg := r.agy
			cfg.Model = c.Model
			return superviseAGY(ctx, dir, agyRequest{Config: cfg, Audited: true, Task: t, Files: contextFiles})
		}
		return runAGY(ctx, dir, r.agy, t, contextFiles, handoffs)
	}
	if c.Provider == "opencode" && c.Status == "available" && c.Mode == "tool_free" &&
		(c.OpenCodeAccount == "" || c.OpenCodeAccount == model.OpenCodeAnonymous) && OpenCodeIdentityMatches(c.Model, c.Fingerprint) &&
		openCodeRouteTransport(c) {
		return runOpenCode(ctx, dir, r.openCodeBinary(c), c, t, contextFiles, handoffs, nil)
	}
	if c.Mode != "fixture" || c.Status != "available" {
		return execution.FixtureInput{}, model.Error("POLICY_DENIED", "live execution requires verified permission and cost evidence")
	}
	if endpoint != nil {
		return execution.RunFixture(ctx, dir, execution.FixtureInput{Harness: endpoint})
	}
	return r.runFixture(ctx, dir, c, t, contextFiles, handoffs)
}

func (r Registry) runFixture(ctx context.Context, dir string, c model.Capability, t model.Task, contextFiles map[string]string, handoffs []model.Handoff) (execution.FixtureInput, error) {
	in := execution.FixtureInput{Summary: "Synthetic adapter completed the offline fixture."}
	// The fixture is explicitly enabled and never interprets the objective as a command.
	if t.Objective == "fixture:slow" {
		in.DelayMillis = 25000
	}
	if t.Objective == "fixture:429" && c.Provider == "fixture-a" {
		in.Failure = "RATE_LIMIT"
	}
	if t.Objective == "fixture:handoff" {
		if len(handoffs) == 1 {
			in.Summary = "Received verified " + handoffs[0].Manifest.Kind + " " + model.Hash([]byte(handoffs[0].Content))
		} else {
			in.Failure = "INVALID_OUTPUT"
		}
	}
	if len(handoffs) == 1 && handoffs[0].Review != nil {
		in.Summary = `{"verdict":"APPROVED","findings":[]}`
		if t.Objective == "fixture:review-reject" {
			in.Summary = `{"verdict":"CHANGES_REQUESTED","findings":[{"severity":"medium","message":"The fixture replaces the expected original value."}]}`
		}
	}
	if t.Mode == "patch" {
		for _, name := range t.AllowedPaths {
			body, ok := contextFiles[name]
			if !ok || strings.ContainsAny(name, " \"") {
				continue
			}
			if body == "before\n" {
				in.Patch = fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1 @@\n-before\n+after\n", name, name, name, name)
				break
			}
			if strings.Contains(body, `"before"`) {
				oldLines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
				newBody := strings.Replace(body, `"before"`, `"after"`, 1)
				newLines := strings.Split(strings.TrimSuffix(newBody, "\n"), "\n")
				var b strings.Builder
				fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", name, name, name, name, len(oldLines), len(newLines))
				for _, l := range oldLines {
					b.WriteString("-" + l + "\n")
				}
				for _, l := range newLines {
					b.WriteString("+" + l + "\n")
				}
				in.Patch = b.String()
				break
			}
		}
	}
	return execution.RunFixture(ctx, dir, in)
}

type Quota struct {
	RetryAt           *time.Time              `json:"retry_at,omitempty"`
	RecoveryState     string                  `json:"recovery_state,omitempty"`
	CooldownScope     string                  `json:"cooldown_scope,omitempty"`
	Endpoint          string                  `json:"endpoint,omitempty"`
	Quality           []model.QualityEvidence `json:"quality_evidence,omitempty"`
	Cost              *model.CostEvidence     `json:"cost,omitempty"`
	LastSuccess       *time.Time              `json:"last_success_at,omitempty"`
	LastFailure       *time.Time              `json:"last_failure_at,omitempty"`
	LastFailureCode   string                  `json:"last_failure_code,omitempty"`
	RetrySource       string                  `json:"retry_source,omitempty"`
	OpenCodeAccount   string                  `json:"opencode_account,omitempty"`
	OpenCodeTransport string                  `json:"opencode_transport,omitempty"`
	OpenCodeProvider  string                  `json:"opencode_provider,omitempty"`
	Provider          string                  `json:"provider"`
	Model             string                  `json:"model,omitempty"`
	HealthScope       string                  `json:"health_scope,omitempty"`
	Bucket            string                  `json:"bucket"`
	Family            string                  `json:"family,omitempty"`
	WindowMinutes     int                     `json:"window_minutes,omitempty"`
	Reason            string                  `json:"reason,omitempty"`
	Unit              string                  `json:"unit"`
	Remaining         *float64                `json:"remaining"`
	State             string                  `json:"state"`
	Source            string                  `json:"source,omitempty"`
	RequestedSource   string                  `json:"requested_source,omitempty"`
	Confidence        string                  `json:"confidence,omitempty"`
	AccountMatch      string                  `json:"account_match"`
	ObservedAt        time.Time               `json:"observed_at,omitzero"`
	ResetAt           *time.Time              `json:"reset_at,omitempty"`
}

func UnknownQuota(provider string) Quota {
	return Quota{Provider: provider, Bucket: "unknown", Unit: "unknown", State: "UNKNOWN", AccountMatch: "UNKNOWN"}
}

func Platform() string { return runtime.GOOS + "/" + runtime.GOARCH }

func hashReader(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// AdapterEffort returns the value expressed by this transport. AGY variants
// encode their fixed effort in the model name and take no separate flag.
func AdapterEffort(c model.Capability, task model.Task) string {
	switch c.Provider {
	case "codex":
		if task.RoutingProfile != "" && !slices.Contains(defaultCodexModels, c.Model) {
			return ""
		}
		return sanitizeCodexEffort(task.TargetEffort)
	case "claude":
		if task.RoutingProfile != "" && !slices.Contains(defaultClaudeModels, c.Model) {
			return ""
		}
		return sanitizeClaudeEffort(task.TargetEffort)
	case "agy":
		for _, level := range []string{"low", "medium", "high"} {
			if strings.HasSuffix(c.Model, "-"+level) {
				return level
			}
		}
	}
	return ""
}

// MatchesCostReceipt compares observed identity fields to the selected route.
func MatchesCostReceipt(c model.Capability, t model.Task) bool {
	if c.Cost == nil || c.Cost.VerifiedRoute == nil || c.Fingerprint == "" || c.Model == "" {
		return false
	}
	expected := model.CostRoute{
		Provider: c.Provider, Model: c.Model, Fingerprint: c.Fingerprint, Adapter: c.Mode,
		Transport: c.OpenCodeTransport, Endpoint: c.OpenCodeEndpoint, Account: c.Cost.Account, Scope: t.AttemptScope(),
	}
	if c.Provider == "opencode" {
		expected.OpenCodeCatalogSHA256 = c.OpenCodeCatalogSHA256
	}
	return *c.Cost.VerifiedRoute == expected
}

// VerifiedIncludedRoute requires a runtime receipt bound to this worker account.
// AGY's documented credit protection alone does not prove the effective charge.
func VerifiedIncludedRoute(c model.Capability, t model.Task) bool {
	cost := c.Cost
	if !MatchesCostReceipt(c, t) || cost.Policy != "SUBSCRIPTION_ONLY" || cost.Status != "ZERO_COST_VERIFIED" ||
		cost.Documented != "VERIFIED" || cost.RuntimeVerified != "VERIFIED" || cost.Account == "" {
		return false
	}
	if matches, _ := (model.PrivateRoute{ExpectedAccount: cost.Account}).AccountMatches(c); !matches {
		return false
	}
	switch c.Provider {
	case "agy":
		return c.Mode == "headless" && AGYWorkerIdentityMatches(c.Model, c.Fingerprint) && AllowsAGYProfile(c, t) &&
			slices.ContainsFunc(c.Profiles, func(p model.ExecutionProfile) bool {
				return p.Name == agyExecutionProfile(c, t) && p.Status == "verified"
			})
	case "claude", "codex":
		// CLI discovery has no subscription receipt by default.
		return c.Mode == "cli" && c.Model != "" && t.DataClass == "synthetic" && t.Mode == "read_only" &&
			slices.Contains([]string{"", "analysis", "restricted"}, t.ExecutionProfile)
	}
	return false
}

// FreeRouteIdentity binds a cost observation to the anonymous OpenCode adapter.
func FreeRouteIdentity(c model.Capability) bool {
	accountMatches, _ := (model.PrivateRoute{ExpectedAccount: model.OpenCodeAnonymous}).AccountMatches(c)
	return c.Provider == "opencode" && c.Mode == "tool_free" && OpenCodeIdentityMatches(c.Model, c.Fingerprint) &&
		accountMatches && c.OpenCodeAccount == model.OpenCodeAnonymous && c.OpenCodeEndpoint == model.OpenCodeFreeEndpoint &&
		openCodeRouteTransport(c)
}

// Version is optional provenance. Only expose a bounded version token from the
// trusted CLI in an empty workspace with provider credentials and updates disabled.
var cliVersionToken = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9_-]* )?v?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9A-Za-z.+-]+)?)$`)

func observedBinaryVersion(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "ahenk-version-")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=/usr/bin:/bin", "LC_ALL=C", "AGY_CLI_DISABLE_AUTO_UPDATE=true", "OPENCODE_DISABLE_AUTOUPDATE=true"}
	var out execution.Limited
	out.Limit = 128
	cmd.Stdout = struct{ io.Writer }{&out}
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil || len(out.Bytes()) >= out.Limit {
		return ""
	}
	match := cliVersionToken.FindStringSubmatch(strings.TrimSpace(string(out.Bytes())))
	if match == nil {
		return ""
	}
	return match[1]
}
