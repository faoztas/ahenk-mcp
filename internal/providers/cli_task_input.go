// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package providers

import (
	"context"
	json "encoding/json/v2"
	"slices"
	"unicode/utf8"

	"github.com/faoztas/ahenk-mcp/internal/execution"
	"github.com/faoztas/ahenk-mcp/internal/model"
)

type cliInput struct {
	text     string
	observed *model.WorkerInputDigest
}

// cliTaskInput consumes only scheduler-supplied snapshot bytes. The trusted
// writer receives the approved paths into its already prepared worktree.
func cliTaskInput(t model.Task, files map[string]string, writes []string, handoffs []model.Handoff) (cliInput, error) {
	if (len(files) > 0 || len(writes) > 0 || len(handoffs) > 0) && t.DataClass != "public" && t.DataClass != "synthetic" {
		return cliInput{}, model.Error("POLICY_DENIED", "CLI context requires an explicit public or synthetic data class")
	}
	paths := slices.Clone(t.AllowedPaths)
	if len(paths) == 0 && len(writes) > 0 {
		paths = slices.Clone(writes)
	}
	slices.Sort(paths)
	for _, path := range paths {
		if !model.SafePath(path) {
			return cliInput{}, model.Error("POLICY_DENIED", "invalid CLI task path")
		}
	}
	for _, path := range writes {
		if !model.ValidTrustedLocalPath(path) || !model.InScope(path, paths) {
			return cliInput{}, model.Error("POLICY_DENIED", "invalid CLI write scope")
		}
	}
	size := 0
	for name, body := range files {
		if !model.SafePath(name) || !model.InScope(name, paths) {
			return cliInput{}, model.Error("POLICY_DENIED", "CLI snapshot exceeds task scope")
		}
		size += len(name) + len(body)
		if size > execution.MaxContext {
			return cliInput{}, model.Error("CONTEXT_LIMIT", "CLI snapshot exceeds size limit")
		}
		if !utf8.ValidString(body) || model.ContainsSecret([]byte(body)) || model.ContainsPersonalData([]byte(body)) {
			return cliInput{}, model.Error("POLICY_DENIED", "CLI snapshot failed content classification")
		}
	}
	instruction := "Complete the objective using the supplied scoped snapshot and acceptance criteria."
	if t.Mode == "patch" {
		instruction = "Apply the requested edits in the worktree within the allowed paths and satisfy the acceptance criteria."
	}
	if len(writes) > 0 {
		instruction = "Edit only write_paths in the worktree. Use allowed_paths for reading. Ahenk runs the registered checks."
	}
	if len(handoffs) > 0 {
		if len(handoffs) != 1 || !cliReviewMatches(handoffs[0], paths) {
			return cliInput{}, model.Error("HANDOFF_INVALID", "CLI reviewer requires a verified diff")
		}
		instruction = model.ReviewInstruction
	}
	writes = slices.Clone(writes)
	slices.Sort(writes)
	payload, err := json.Marshal(struct {
		Instruction  string            `json:"instruction"`
		Objective    string            `json:"objective"`
		Acceptance   []model.Check     `json:"acceptance"`
		AllowedPaths []string          `json:"allowed_paths"`
		WritePaths   []string          `json:"write_paths,omitempty"`
		Files        map[string]string `json:"files,omitempty"`
		Handoffs     []model.Handoff   `json:"verified_handoffs,omitempty"`
	}{instruction, t.Objective, t.Acceptance, paths, writes, files, handoffs}, json.Deterministic(true))
	if len(payload) > execution.MaxArtifact {
		return cliInput{}, model.Error("CONTEXT_LIMIT", "CLI input exceeds size limit")
	}
	if err != nil || model.ContainsSecret(payload) || model.ContainsPersonalData(payload) {
		return cliInput{}, model.Error("POLICY_DENIED", "CLI input failed content classification")
	}
	input := cliInput{text: string(payload)}
	if t.Mode == "read_only" && t.DataClass == "synthetic" && len(writes) == 0 {
		t.AllowedPaths = paths
		digest := model.DigestWorkerInput(t, files, writes, handoffs)
		input.observed = &digest
	}
	return input, nil
}

// The scheduler owns artifact lookup. Recheck the body and the metadata that
// will travel alongside it at the CLI serialization boundary.
func cliReviewMatches(h model.Handoff, paths []string) bool {
	m, review := h.Manifest, h.Review
	if review == nil || m.Kind != "diff" || !model.ValidID(m.SourceJobID) || m.SourceAttempt < 1 ||
		!model.ValidID(m.SnapshotID) || h.Content == "" || m.SHA256 != model.Hash([]byte(h.Content)) ||
		len(review.ChangedPaths) == 0 || m.AcceptanceSHA256 != model.Digest(review.Acceptance) ||
		len(m.AcceptanceIDs) != len(review.Acceptance) {
		return false
	}
	for i, criterion := range review.Acceptance {
		if criterion.ID != m.AcceptanceIDs[i] {
			return false
		}
	}
	for _, path := range review.ChangedPaths {
		if !model.SafePath(path) || !model.InScope(path, paths) {
			return false
		}
	}
	return true
}

func (r Registry) runScopedCLI(ctx context.Context, attemptDir, work string, c model.Capability, t model.Task, files map[string]string, writes []string, handoffs []model.Handoff, sandbox SandboxMode) (execution.FixtureInput, error) {
	input, err := cliTaskInput(t, files, writes, handoffs)
	if err != nil {
		return execution.FixtureInput{}, err
	}
	modelID := c.Model
	if modelID == "" {
		modelID = r.claude.Model
		if c.Provider == "codex" {
			modelID = r.codex.Model
		}
	}
	bin := r.cliPath(c.Provider, modelID)
	identityRequired := t.RoutingProfile == model.RoutingProfilePrice || c.AttestedAccount != "" || c.AttestedAccountSHA256 != "" || (c.Cost != nil && c.Cost.VerifiedRoute != nil)
	if identityRequired && c.Fingerprint == "" {
		return execution.FixtureInput{}, model.Error("BINARY_UNVERIFIED", "CLI route requires a verified executable.")
	}
	if err := verifyCLIBinary(bin, c.Fingerprint); err != nil {
		return execution.FixtureInput{}, err
	}
	var out execution.FixtureInput
	observe := func() { out.ObservedInput = input.observed }
	switch c.Provider {
	case "codex":
		effort := AdapterEffort(c, t)
		res, err := runCodexCLI(ctx, attemptDir, work, modelID, effort, input.text, sandbox, bin, c.Fingerprint, workerEnv(work, t), observe)
		if err != nil {
			return out, err
		}
		out.Codex, out.Summary = &res.Evidence, res.Output
		return out, nil
	default:
		res, err := runClaudeCLI(ctx, attemptDir, work, modelID, AdapterEffort(c, t), input.text, sandbox, bin, workerEnv(work, t), observe)
		if err != nil {
			return out, err
		}
		out.Claude, out.Summary = &res.Evidence, res.Output
		return out, nil
	}
}
