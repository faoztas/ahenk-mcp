// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"path/filepath"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

// RegisteredRepoForCWD finds an existing repository without changing its policy.
// Discovery requires an explicit absolute Git directory and never registers it.
func (e *Engine) RegisteredRepoForCWD(cwd string) (string, error) {
	if !filepath.IsAbs(cwd) {
		return "", model.Error("INVALID_INPUT", "cwd must be an absolute Git directory")
	}
	root, err := detectGitRoot(cwd)
	if err != nil {
		return "", model.Error("INVALID_INPUT", "cwd must be an absolute Git directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(root) {
		return "", model.Error("INVALID_INPUT", "cwd must be an absolute Git directory")
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	var found string
	for id, repo := range e.cfg.Repositories {
		registeredRoot, err := filepath.EvalSymlinks(repo.Root)
		if err != nil || registeredRoot != root {
			continue
		}
		if found != "" {
			return "", model.GateError("REPO_AMBIGUOUS", "REPO_AMBIGUOUS",
				"more than one repository registration matches the working directory", "specify_repo_id")
		}
		found = id
	}
	if found == "" {
		return "", model.GateError("REPO_NOT_REGISTERED", "REPO_NOT_REGISTERED",
			"repository is not registered", "register_repository_in_config")
	}
	return found, nil
}
