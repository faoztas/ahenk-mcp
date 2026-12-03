// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/faoztas/ahenk-mcp/internal/model"
	_ "modernc.org/sqlite"
)

const readOnlyStateQuery = "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(3000)"

var ErrBusy = errors.New("state already has a scheduler")
var ErrConflict = errors.New("request ID already has different arguments")

type Store struct {
	db   *sql.DB
	lock *os.File
	Dir  string
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	actual, err := stateDirectory(dir)
	if err != nil {
		return nil, err
	}
	fd, err := syscall.Open(filepath.Join(actual, "owner.lock"), syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(fd), "owner.lock")
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	s := &Store{Dir: actual, lock: lock}
	if err := s.init(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.reconcileLegacyDispatch(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func stateDirectory(dir string) (string, error) {
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(actual)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", fmt.Errorf("state directory must be private and owned by the current user")
	}
	return actual, nil
}

// jobRecord preserves task field presence privately in the existing JSON body.
type jobRecord struct {
	*model.Job
	HasComplexity bool `json:"has_complexity,omitempty"`
	WorkerDepth   int  `json:"worker_depth,omitempty"`
}

func marshalJob(j model.Job) ([]byte, error) {
	// Legacy rows may contain arbitrary CLI diagnostics. Clean those on the next
	// save without mutating the scheduler's in-memory snapshot.
	copied := false
	for i, a := range j.Attempts {
		if !isDiagnosticCLI(a.Provider) || a.ProviderReason == cliProviderReason(a.ProviderReason) {
			continue
		}
		if !copied {
			j.Attempts = slices.Clone(j.Attempts)
			copied = true
		}
		j.Attempts[i].ProviderReason = ""
	}
	return json.Marshal(jobRecord{Job: &j, HasComplexity: j.Task.HasComplexity, WorkerDepth: j.Task.WorkerDepth})
}

func unmarshalJob(body []byte, j *model.Job) error {
	record := jobRecord{Job: j}
	if err := json.Unmarshal(body, &record); err != nil {
		return err
	}
	j.Task.WorkerDepth = record.WorkerDepth
	j.Task.HasComplexity = record.HasComplexity || j.Task.Complexity != 0
	return nil
}

type JobEvidence struct {
	model.Job
	RunningAudited   bool
	CompletedAudited bool
}

// ReadEvidence reads a consistent snapshot of the existing jobs and audit log
// without acquiring scheduler ownership or initializing the state.
func ReadEvidence(ctx context.Context, dir string) (string, []JobEvidence, error) {
	actual, db, err := openEvidenceDB(dir)
	if err != nil {
		return "", nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `
		SELECT jobs.body, COALESCE(jobs.request, ''), COUNT(CASE WHEN audit.status=? THEN 1 END)>0, COUNT(CASE WHEN audit.status=? THEN 1 END)>0
		FROM jobs LEFT JOIN audit ON audit.job=jobs.id GROUP BY jobs.id ORDER BY jobs.rowid DESC`, model.Running, model.Completed)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var jobs []JobEvidence
	for rows.Next() {
		var j JobEvidence
		var body []byte
		if err := rows.Scan(&body, &j.RequestID, &j.RunningAudited, &j.CompletedAudited); err != nil {
			return "", nil, err
		}
		if err := unmarshalJob(body, &j.Job); err != nil {
			return "", nil, err
		}
		jobs = append(jobs, j)
	}
	return actual, jobs, rows.Err()
}

func openEvidenceDB(dir string) (string, *sql.DB, error) {
	actual, err := stateDirectory(dir)
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(actual, "state.sqlite")
	info, err := os.Lstat(path)
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", nil, errors.New("unsafe state database")
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: readOnlyStateQuery}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return "", nil, err
	}
	return actual, db, nil
}

func (s *Store) init() error {
	dbPath := filepath.Join(s.Dir, "state.sqlite")
	f, err := syscall.Open(dbPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	syscall.Close(f)
	s.db, err = sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	s.db.SetMaxOpenConns(1)
	if _, err = s.db.Exec("PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000"); err != nil {
		return err
	}
	var version int
	if err = s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	const circuitTable = `CREATE TABLE IF NOT EXISTS pruned_opencode_circuit (
        singleton INTEGER PRIMARY KEY CHECK(singleton=1), sequence INTEGER NOT NULL, decision TEXT NOT NULL)`
	if version > 2 {
		return fmt.Errorf("unsupported state schema %d", version)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if version == 0 {
		_, err = tx.Exec(`
		CREATE TABLE jobs (id TEXT PRIMARY KEY, repo TEXT NOT NULL, request TEXT, digest TEXT, body BLOB NOT NULL, UNIQUE(repo, request));
		CREATE TABLE audit (seq INTEGER PRIMARY KEY, job TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE, at TEXT NOT NULL, status TEXT NOT NULL, reason TEXT NOT NULL);`)
		if err != nil {
			return err
		}
	}

	if version < 2 {
		_, err = tx.Exec(`
		CREATE TABLE IF NOT EXISTS provider_quota_state (
			provider_id TEXT PRIMARY KEY,
			tier_name TEXT NOT NULL,
			window_duration_hours REAL NOT NULL,
			requests_used_in_window INTEGER NOT NULL DEFAULT 0,
			max_window_requests INTEGER NOT NULL,
			health_pct REAL NOT NULL DEFAULT 1.0,
			circuit_state TEXT NOT NULL DEFAULT 'CLOSED',
			retry_after_utc TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS job_routing_audit (
			job_id TEXT NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
			task_category TEXT NOT NULL,
			attempt_number INTEGER NOT NULL DEFAULT 1,
			assigned_model TEXT NOT NULL,
			assigned_effort TEXT NOT NULL,
			route_reason TEXT NOT NULL,
			quota_pressure_at_dispatch REAL NOT NULL,
			dispatch_status TEXT NOT NULL,
			latency_ms INTEGER,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (job_id, attempt_number)
		);
		CREATE INDEX IF NOT EXISTS idx_routing_audit_created ON job_routing_audit(created_at);
		PRAGMA user_version=2;`)
		if err != nil {
			return err
		}
	}
	if version == 2 {
		if err := migrateAGYQuotaKey(tx); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(circuitTable); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Close() {
	if s.db != nil {
		s.db.Close()
	}
	s.lock.Close()
}

func (s *Store) Insert(jobs []model.Job, digest string) (string, error) {
	return s.InsertWithAdmission(jobs, digest, nil)
}

// InsertWithAdmission returns an existing matching request even when new
// submissions would fail the current admission check.
func (s *Store) InsertWithAdmission(jobs []model.Job, digest string, admissionErr error) (string, error) {
	id, _, err := s.InsertRouted(context.Background(), jobs, digest, admissionErr, nil, nil)
	return id, err
}

func (s *Store) SubmissionDigest(ctx context.Context, job model.Job) (string, error) {
	var digest string
	err := s.db.QueryRowContext(ctx, "SELECT digest FROM jobs WHERE id=? AND repo=? AND request=?", job.ID, job.RepoID, job.RequestID).Scan(&digest)
	return digest, err
}

type LegacyMatch func(digest string, job model.Job, first *JobRoutingAudit) bool

// InsertRouted commits the first routing decision alongside the job that owns it.
func (s *Store) InsertRouted(ctx context.Context, jobs []model.Job, digest string, admissionErr error, initial *JobRoutingAudit, legacyMatch LegacyMatch) (string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	first := jobs[0]
	var existing, previous string
	var body []byte
	err = tx.QueryRowContext(ctx, "SELECT id,digest,body FROM jobs WHERE repo=? AND request=?", first.RepoID, first.RequestID).Scan(&existing, &previous, &body)
	if err == nil {
		if previous == digest {
			return existing, false, nil
		}
		if legacyMatch != nil {
			var job model.Job
			if err := unmarshalJob(body, &job); err != nil {
				return "", false, err
			}
			audit, err := scanRoutingAudit(tx.QueryRowContext(ctx, routingAuditSelect+" WHERE job_id=? AND attempt_number=1", existing))
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", false, err
			}
			if legacyMatch(previous, job, audit) {
				return existing, false, nil
			}
		}
		return "", false, ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}
	if admissionErr != nil {
		return "", false, admissionErr
	}
	if err := insertJobs(ctx, tx, jobs, digest); err != nil {
		return "", false, err
	}
	if initial != nil {
		if err := insertRoutingAuditTx(ctx, tx, *initial); err != nil {
			return "", false, err
		}
	}
	// Commit arbitrates concurrent cancellation. Once it succeeds the receipt
	// belongs to the scheduler, even if the caller has since disconnected.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return "", false, context.DeadlineExceeded
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return first.ID, true, nil
}

func insertJobs(ctx context.Context, tx *sql.Tx, jobs []model.Job, digest string) error {
	for _, j := range jobs {
		b, err := marshalJob(j)
		if err != nil {
			return err
		}
		var key any
		if j.RequestID != "" {
			key = j.RequestID
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO jobs(id,repo,request,digest,body) VALUES(?,?,?,?,?)", j.ID, j.RepoID, key, digest, b); err != nil {
			return err
		}
		if err := audit(ctx, tx, j); err != nil {
			return err
		}
	}
	return nil
}

// Expand replaces one claimed planning job and inserts its DAG in one
// transaction. A crash cannot leave a partially visible batch.
func (s *Store) Expand(parent model.Job, children []model.Job) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	b, err := marshalJob(parent)
	if err != nil {
		return err
	}
	r, err := tx.Exec(`UPDATE jobs SET body=? WHERE id=? AND repo=? AND json_extract(body,'$.status') IN (?,?) AND
		COALESCE(json_array_length(json_extract(body,'$.children')),0)=0`, b, parent.ID, parent.RepoID, model.Running, model.Verifying)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	if err := audit(context.Background(), tx, parent); err != nil {
		return err
	}
	if err := insertJobs(context.Background(), tx, children, ""); err != nil {
		return err
	}
	return tx.Commit()
}

func audit(ctx context.Context, tx *sql.Tx, j model.Job) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO audit(job,at,status,reason) VALUES(?,?,?,?)", j.ID, time.Now().UTC().Format(time.RFC3339Nano), j.Status, j.Reason)
	return err
}

func (s *Store) Save(jobs ...model.Job) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, j := range jobs {
		b, err := marshalJob(j)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE jobs SET body=? WHERE id=?", b, j.ID); err != nil {
			return err
		}
		if err = audit(context.Background(), tx, j); err != nil {
			return err
		}
		if err = syncTerminalRoutingAudit(tx, j); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) All() ([]model.Job, error) {
	rows, err := s.db.Query("SELECT body,COALESCE(request,'') FROM jobs ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []model.Job
	for rows.Next() {
		var b []byte
		var j model.Job
		if err := rows.Scan(&b, &j.RequestID); err != nil {
			return nil, err
		}
		if err := unmarshalJob(b, &j); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (s *Store) Delete(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Keep the newest recovery or explicitly shared trip after its job expires.
	_, err = tx.Exec(`INSERT INTO pruned_opencode_circuit(singleton,sequence,decision)
        SELECT 1, attempt.value ->> '$.opencode_circuit.sequence', attempt.value -> '$.opencode_circuit'
        FROM jobs, json_each(jobs.body,'$.attempts') AS attempt
        WHERE jobs.id=? AND attempt.value ->> '$.provider'='opencode'
          AND attempt.value ->> '$.finished_at' IS NOT NULL
          AND attempt.value ->> '$.opencode_circuit.sequence' > 0
          AND (attempt.value ->> '$.opencode_circuit.until' IS NULL
               OR attempt.value ->> '$.provider_rate_limit_scope' IN ('provider', 'pool', 'account'))
        ORDER BY 2 DESC LIMIT 1
        ON CONFLICT(singleton) DO UPDATE SET sequence=excluded.sequence, decision=excluded.decision
        WHERE excluded.sequence>pruned_opencode_circuit.sequence`, id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM jobs WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PrunedOpenCodeCircuit() (model.OpenCodeCircuitDecision, error) {
	var d model.OpenCodeCircuitDecision
	var body []byte
	err := s.db.QueryRow("SELECT decision FROM pruned_opencode_circuit WHERE singleton=1").Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return d, nil
	}
	if err == nil {
		err = json.Unmarshal(body, &d)
	}
	return d, err
}
