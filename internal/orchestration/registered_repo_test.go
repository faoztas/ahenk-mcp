// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

func TestRegisteredRepoForCWD(t *testing.T) {
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "nested")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	nonGit := t.TempDir()

	for _, tc := range []struct {
		name, cwd, id, code, action string
		repositories                map[string]model.Repo
	}{
		{name: "root", cwd: root, id: "demo", repositories: map[string]model.Repo{"demo": {Root: root}}},
		{name: "subdirectory", cwd: subdir, id: "demo", repositories: map[string]model.Repo{"demo": {Root: root}}},
		{name: "input alias", cwd: alias, id: "demo", repositories: map[string]model.Repo{"demo": {Root: root}}},
		{name: "registered alias", cwd: root, id: "demo", repositories: map[string]model.Repo{"demo": {Root: alias}}},
		{name: "empty", code: "INVALID_INPUT"},
		{name: "relative", cwd: "nested", code: "INVALID_INPUT"},
		{name: "non-git", cwd: nonGit, code: "INVALID_INPUT"},
		{name: "missing", cwd: filepath.Join(nonGit, "missing"), code: "INVALID_INPUT"},
		{name: "unregistered", cwd: root, code: "REPO_NOT_REGISTERED", action: "register_repository_in_config", repositories: map[string]model.Repo{}},
		{name: "ambiguous", cwd: subdir, code: "REPO_AMBIGUOUS", action: "specify_repo_id", repositories: map[string]model.Repo{"first": {Root: root}, "second": {Root: alias}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{cfg: model.Config{Repositories: tc.repositories}}
			before := model.Digest(e.cfg.Repositories)
			id, err := e.RegisteredRepoForCWD(tc.cwd)
			if id != tc.id {
				t.Errorf("repo ID %q, want %q", id, tc.id)
			}
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var fault *model.Fault
				if !errors.As(err, &fault) {
					t.Fatalf("expected structured fault, got %v", err)
				}
				if fault.Code != tc.code || fault.NextAction != tc.action || fault.Retryable {
					t.Errorf("fault = %+v, want code %q and action %q", fault, tc.code, tc.action)
				}
				if tc.action != "" && fault.Gate != tc.code {
					t.Errorf("gate %q, want %q", fault.Gate, tc.code)
				}
				if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), nonGit) || strings.Contains(err.Error(), alias) {
					t.Errorf("fault disclosed a local path")
				}
			}
			if after := model.Digest(e.cfg.Repositories); after != before {
				t.Error("lookup changed registered repository policies")
			}
		})
	}
}
