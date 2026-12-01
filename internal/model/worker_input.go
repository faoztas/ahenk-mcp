// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package model

import "slices"

// WorkerInputDigest contains digests observed at the worker input boundary.
// Hash the objective text, the ordered acceptance criteria, and the authorized
// context separately. Context includes sorted read/write paths, scoped file
// names and contents, and any verified handoff. Exclude provider framing.
type WorkerInputDigest struct {
	ObjectiveSHA256  string `json:"objective_sha256"`
	AcceptanceSHA256 string `json:"acceptance_sha256"`
	ContextSHA256    string `json:"context_sha256"`
}

// DigestWorkerInput hashes the logical content supplied to the worker. Provider flags, prompt wrappers,
// routing preferences and per-job handoff identifiers do not enter the digest.
func DigestWorkerInput(task Task, files map[string]string, writes []string, handoffs []Handoff) WorkerInputDigest {
	reads, writes := slices.Clone(task.AllowedPaths), slices.Clone(writes)
	slices.Sort(reads)
	slices.Sort(writes)
	type artifact struct {
		Kind          string
		ContentSHA256 string
		Review        *ReviewInput
	}
	var artifacts []artifact
	for _, h := range handoffs {
		artifacts = append(artifacts, artifact{h.Manifest.Kind, Hash([]byte(h.Content)), h.Review})
	}
	context := struct {
		Mode       string
		DataClass  string
		ReadPaths  []string          `json:",omitempty"`
		WritePaths []string          `json:",omitempty"`
		Files      map[string]string `json:",omitempty"`
		Artifacts  []artifact        `json:",omitempty"`
	}{task.Mode, task.DataClass, reads, writes, files, artifacts}
	return WorkerInputDigest{ObjectiveSHA256: Hash([]byte(task.Objective)),
		AcceptanceSHA256: Digest(append([]Check{}, task.Acceptance...)),
		ContextSHA256:    Digest(context)}
}
