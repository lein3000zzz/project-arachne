package harness

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ JobStore = (*PostgresJobStore)(nil)

type PostgresJobStore struct {
	pool *pgxpool.Pool
}

func NewPostgresJobStore(pool *pgxpool.Pool) *PostgresJobStore {
	return &PostgresJobStore{pool: pool}
}

const jobSelectColumns = `
	id::text, owner_id::text, driver_id::text, kind, status,
	payload, result, error, progress_stage, claimed_by,
	lease_until, created_at, started_at, finished_at
`

const jobSelectColumnsAliased = `
	j.id::text, j.owner_id::text, j.driver_id::text, j.kind, j.status,
	j.payload, j.result, j.error, j.progress_stage, j.claimed_by,
	j.lease_until, j.created_at, j.started_at, j.finished_at
`

func scanJob(row interface{ Scan(dest ...any) error }) (Job, error) {
	var (
		job        Job
		payloadRaw []byte
		resultRaw  []byte
	)

	err := row.Scan(
		&job.ID,
		&job.OwnerID,
		&job.DriverID,
		&job.Kind,
		&job.Status,
		&payloadRaw,
		&resultRaw,
		&job.Error,
		&job.ProgressStage,
		&job.ClaimedBy,
		&job.LeaseUntil,
		&job.CreatedAt,
		&job.StartedAt,
		&job.FinishedAt,
	)
	if err != nil {
		return Job{}, err
	}

	if len(payloadRaw) > 0 {
		_ = json.Unmarshal(payloadRaw, &job.Payload)
	}
	if len(resultRaw) > 0 {
		var res JobResult
		if err := json.Unmarshal(resultRaw, &res); err == nil {
			job.Result = &res
		}
	}

	return job, nil
}

func (s *PostgresJobStore) UpsertWorkerDriver(ctx context.Context, d Driver, seenAt time.Time) (Driver, error) {
	capsJSON, err := marshalJSONObject(d.Capabilities)
	if err != nil {
		return Driver{}, err
	}
	metaJSON, err := marshalJSONObject(d.Metadata)
	if err != nil {
		return Driver{}, err
	}

	var out DriverRecord
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var existingID string
		findErr := tx.QueryRow(ctx, `
			SELECT id::text
			FROM agent_drivers
			WHERE owner_id = $1 AND name = $2 AND kind = $3
			ORDER BY updated_at DESC
			LIMIT 1`, d.OwnerID, d.Name, string(d.Kind)).Scan(&existingID)

		switch {
		case findErr == nil:
			rec, err := scanDriverRecord(tx.QueryRow(ctx, `
				UPDATE agent_drivers
				SET provider = $2,
					model = $3,
					max_concurrency = $4,
					status = 'online',
					last_seen_at = $5,
					capabilities = $6,
					metadata = $7,
					updated_at = now()
				WHERE id = $1
				RETURNING `+driverSelectColumns,
				existingID, d.Provider, d.Model, d.MaxConcurrency,
				seenAt, capsJSON, metaJSON,
			))
			if err != nil {
				return err
			}
			out = rec
			return nil
		case errors.Is(findErr, pgx.ErrNoRows):
			rec, err := scanDriverRecord(tx.QueryRow(ctx, `
				INSERT INTO agent_drivers (
					owner_id, name, kind, provider, model,
					max_concurrency, status, last_seen_at, capabilities, metadata
				) VALUES (
					$1, $2, $3, $4, $5,
					$6, 'online', $7, $8, $9
				)
				RETURNING `+driverSelectColumns,
				d.OwnerID, d.Name, string(d.Kind), d.Provider, d.Model,
				d.MaxConcurrency, seenAt, capsJSON, metaJSON,
			))
			if err != nil {
				return err
			}
			out = rec
			return nil
		default:
			return findErr
		}
	})
	if err != nil {
		return Driver{}, err
	}

	return out.Driver, nil
}

func (s *PostgresJobStore) GetDriver(ctx context.Context, driverID string) (Driver, error) {
	rec, err := scanDriverRecord(s.pool.QueryRow(ctx, `
		SELECT `+driverSelectColumns+`
		FROM agent_drivers
		WHERE id = $1`, driverID))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Driver{}, ErrDriverNotFound
	}
	if err != nil {
		return Driver{}, err
	}
	return rec.Driver, nil
}

func (s *PostgresJobStore) UpdateDriverHeartbeat(ctx context.Context, driverID, status string, seenAt time.Time, metadata map[string]any) error {
	metaJSON, err := marshalJSONObject(metadata)
	if err != nil {
		return err
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE agent_drivers
		SET last_seen_at = $2,
			status = CASE WHEN $3 <> '' THEN $3 ELSE status END,
			metadata = $4,
			updated_at = now()
		WHERE id = $1`, driverID, seenAt, status, metaJSON)
	if isInvalidUUID(err) {
		return ErrDriverNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDriverNotFound
	}
	return nil
}

func (s *PostgresJobStore) CreateJob(ctx context.Context, job Job) (Job, error) {
	payloadJSON, err := json.Marshal(job.Payload)
	if err != nil {
		return Job{}, err
	}

	kind := job.Kind
	if kind == "" {
		kind = JobKindChatTurn
	}
	status := job.Status
	if status == "" {
		status = JobStatusQueued
	}

	created, err := scanJob(s.pool.QueryRow(ctx, `
		INSERT INTO harness_jobs (owner_id, driver_id, kind, status, payload)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+jobSelectColumns,
		job.OwnerID, job.DriverID, kind, status, payloadJSON,
	))
	if err != nil {
		return Job{}, err
	}
	return created, nil
}

func (s *PostgresJobStore) GetJob(ctx context.Context, jobID string) (Job, error) {
	job, err := scanJob(s.pool.QueryRow(ctx, `
		SELECT `+jobSelectColumns+`
		FROM harness_jobs
		WHERE id = $1`, jobID))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *PostgresJobStore) ListQueuedJobsForDriver(ctx context.Context, driverID, driverOwnerID string, driverShared bool) ([]Job, error) {
	var (
		rows pgx.Rows
		err  error
	)

	if driverShared {
		rows, err = s.pool.Query(ctx, `
			SELECT `+jobSelectColumns+`
			FROM harness_jobs
			WHERE driver_id = $1 AND status = 'queued'
			ORDER BY created_at ASC`, driverID)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT `+jobSelectColumns+`
			FROM harness_jobs
			WHERE driver_id = $1 AND owner_id = $2 AND status = 'queued'
			ORDER BY created_at ASC`, driverID, driverOwnerID)
	}
	if isInvalidUUID(err) {
		return []Job{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Job, error) {
		return scanJob(row)
	})
}

func (s *PostgresJobStore) ClaimJob(ctx context.Context, jobID, driverOwnerID, workerID string, startedAt, leaseUntil time.Time) (Job, error) {
	job, err := scanJob(s.pool.QueryRow(ctx, `
		UPDATE harness_jobs j
		SET status = 'claimed',
			claimed_by = COALESCE(NULLIF($2, ''), j.driver_id::text),
			started_at = $3,
			lease_until = $4
		FROM agent_drivers d
		WHERE j.id = $1
		  AND j.driver_id = d.id
		  AND d.owner_id = $5
		  AND j.status = 'queued'
		RETURNING `+jobSelectColumnsAliased,
		jobID, workerID, startedAt, leaseUntil, driverOwnerID,
	))
	if err == nil {
		return job, nil
	}
	if isInvalidUUID(err) {
		return Job{}, ErrJobNotFound
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Job{}, err
	}

	// Distinguish missing job, foreign driver ownership, and already-claimed job.
	var (
		status    string
		actualOwn string
	)
	checkErr := s.pool.QueryRow(ctx, `
		SELECT j.status, d.owner_id::text
		FROM harness_jobs j
		JOIN agent_drivers d ON d.id = j.driver_id
		WHERE j.id = $1`, jobID).Scan(&status, &actualOwn)
	if errors.Is(checkErr, pgx.ErrNoRows) || isInvalidUUID(checkErr) {
		return Job{}, ErrJobNotFound
	}
	if checkErr != nil {
		return Job{}, checkErr
	}
	if actualOwn != driverOwnerID {
		return Job{}, ErrJobForbidden
	}

	return Job{}, ErrJobAlreadyClaimed
}

func (s *PostgresJobStore) UpdateJobProgress(ctx context.Context, jobID, stage string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE harness_jobs
		SET progress_stage = $2,
			status = CASE WHEN status IN ('claimed', 'running') THEN 'running' ELSE status END
		WHERE id = $1`, jobID, stage)
	if isInvalidUUID(err) {
		return ErrJobNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrJobNotFound
	}
	return nil
}

func (s *PostgresJobStore) RenewJobLease(ctx context.Context, jobID string, leaseUntil time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE harness_jobs
		SET lease_until = greatest(lease_until, $2)
		WHERE id = $1 AND status IN ('claimed', 'running')`, jobID, leaseUntil)
	if isInvalidUUID(err) {
		return ErrJobNotFound
	}
	return err
}

func (s *PostgresJobStore) RenewDriverLeases(ctx context.Context, driverID string, jobs int, leaseUntil time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE harness_jobs
		SET lease_until = greatest(lease_until, $3)
		WHERE status IN ('claimed', 'running')
		  AND id IN (
			SELECT id FROM harness_jobs
			WHERE driver_id = $1 AND status IN ('claimed', 'running')
			ORDER BY started_at DESC, id DESC
			LIMIT $2
		  )`, driverID, jobs, leaseUntil)
	if isInvalidUUID(err) {
		return ErrDriverNotFound
	}
	return err
}

func (s *PostgresJobStore) ExpireJobs(ctx context.Context, now time.Time, errMsg string) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE harness_jobs
		SET status = 'failed',
			error = $2,
			finished_at = $1
		WHERE status IN ('claimed', 'running') AND lease_until < $1
		RETURNING `+jobSelectColumns, now, errMsg)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Job, error) {
		return scanJob(row)
	})
}

// whyNotEnded explains an update that found no unfinished job.
func (s *PostgresJobStore) whyNotEnded(ctx context.Context, jobID string) error {
	job, err := s.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	return job.finishedError()
}

func (s *PostgresJobStore) CompleteJob(ctx context.Context, jobID string, res JobResult, finishedAt time.Time) (Job, error) {
	resJSON, err := json.Marshal(res)
	if err != nil {
		return Job{}, err
	}

	job, err := scanJob(s.pool.QueryRow(ctx, `
		UPDATE harness_jobs
		SET status = 'completed',
			result = $2,
			finished_at = $3
		WHERE id = $1 AND status IN ('queued', 'claimed', 'running')
		RETURNING `+jobSelectColumns, jobID, resJSON, finishedAt))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, s.whyNotEnded(ctx, jobID)
	}
	if isInvalidUUID(err) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *PostgresJobStore) FailJob(ctx context.Context, jobID, errMsg string, finishedAt time.Time) (Job, error) {
	job, err := scanJob(s.pool.QueryRow(ctx, `
		UPDATE harness_jobs
		SET status = 'failed',
			error = $2,
			finished_at = $3
		WHERE id = $1 AND status IN ('queued', 'claimed', 'running')
		RETURNING `+jobSelectColumns, jobID, errMsg, finishedAt))
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, s.whyNotEnded(ctx, jobID)
	}
	if isInvalidUUID(err) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return job, nil
}

func (s *PostgresJobStore) CancelJob(ctx context.Context, jobID, errMsg string, finishedAt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE harness_jobs
		SET status = 'cancelled',
			error = $2,
			finished_at = $3
		WHERE id = $1 AND status IN ('queued', 'claimed', 'running')`,
		jobID, errMsg, finishedAt)
	if isInvalidUUID(err) {
		return ErrJobNotFound
	}
	return err
}

func (s *PostgresJobStore) ListJobsByOwner(ctx context.Context, ownerID string, limit int) ([]Job, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+jobSelectColumns+`
		FROM harness_jobs
		WHERE owner_id = $1
		ORDER BY created_at DESC
		LIMIT $2`, ownerID, limit)
	if isInvalidUUID(err) {
		return []Job{}, nil
	}
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Job, error) {
		return scanJob(row)
	})
}
