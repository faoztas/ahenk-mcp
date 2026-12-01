// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"os"

	"github.com/faoztas/ahenk-mcp/internal/model"
)

type JobDiagnostics struct {
	JobID        string `json:"job_id"`
	Status       string `json:"status"`
	AttemptCount int    `json:"attempt_count"`
	RoutingEvidence
}

// RecentJobDiagnostics reads only the selected repo's current-policy jobs,
// including when another process owns the scheduler.
func RecentJobDiagnostics(ctx context.Context, cfg model.Config, repoID string, identity func(model.Job) ModelIdentity) ([]JobDiagnostics, error) {
	result := []JobDiagnostics{}
	repo, ok := cfg.Repositories[repoID]
	if !ok {
		return nil, errors.New("unknown repository")
	}
	dir, err := RoutingPreferenceStateDir(cfg)
	if err != nil {
		return nil, err
	}
	_, db, err := openEvidenceDB(dir)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	digest := repo.PolicyDigest()
	rows, err := db.QueryContext(ctx, `
 SELECT body FROM jobs
 WHERE repo=? AND json_extract(CAST(body AS TEXT),'$.policy_digest')=?
 ORDER BY rowid DESC LIMIT 20`, repoID, digest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var j model.Job
		if err := unmarshalJob(body, &j); err != nil {
			return nil, err
		}
		if j.RepoID != repoID || j.PolicyDigest != digest || !model.ValidID(j.ID) || model.ContainsSecret([]byte(j.ID)) {
			continue
		}
		status := j.Status
		switch status {
		case model.Created, model.Queued, model.Running, model.Verifying, model.RetryWait, model.Cancelling, model.Paused, model.Interrupted, model.Completed, model.Failed, model.Cancelled, model.TimedOut, model.Blocked, model.NotRun:
		default:
			status = "UNKNOWN"
		}
		result = append(result, JobDiagnostics{JobID: j.ID, Status: status, AttemptCount: len(j.Attempts), RoutingEvidence: ProjectRoutingEvidence(j, identity(j))})
	}
	return result, rows.Err()
}
