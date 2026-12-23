//go:build integration

package harness

import (
	"context"
	"errors"
	"testing"
	"time"
	"web-crawler/internal/database/dbtest"
)

func TestPostgresJobLeases(t *testing.T) {
	pool := dbtest.NewPool(t)
	store := NewPostgresJobStore(pool)
	ctx := context.Background()

	var owner string
	if err := pool.QueryRow(ctx, `INSERT INTO users (username, password_hash) VALUES ('lein', 'x') RETURNING id::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	drv, err := store.UpsertWorkerDriver(ctx, Driver{OwnerID: owner, Name: "W", Kind: KindWorkerCLI, MaxConcurrency: 2}, now)
	if err != nil {
		t.Fatal(err)
	}

	claim := func(started time.Time, lease time.Duration) string {
		t.Helper()
		job, err := store.CreateJob(ctx, Job{OwnerID: owner, DriverID: drv.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ClaimJob(ctx, job.ID, owner, "w", started, started.Add(lease)); err != nil {
			t.Fatal(err)
		}
		return job.ID
	}
	wantLease := func(what, id string, want time.Time) {
		t.Helper()
		job, err := store.GetJob(ctx, id)
		if err != nil || job.LeaseUntil == nil || !job.LeaseUntil.Equal(want) {
			t.Errorf("%s: lease %v, %v; want %v", what, job.LeaseUntil, err, want)
		}
	}

	older, newer := claim(now, time.Minute), claim(now.Add(time.Second), time.Minute)

	if err := store.RenewDriverLeases(ctx, drv.ID, []string{older, "not-a-uuid"}, now.Add(90*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantLease("the job named", older, now.Add(90*time.Second))
	wantLease("the job not named", newer, now.Add(61*time.Second))

	if err := store.RenewDriverLeases(ctx, drv.ID, []string{newer}, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.RenewDriverLeases(ctx, drv.ID, nil, now.Add(100*time.Second)); err != nil {
		t.Fatal(err)
	}
	wantLease("all of the driver's", older, now.Add(100*time.Second))
	wantLease("one leased for longer", newer, now.Add(5*time.Minute))

	if err := store.RenewJobLease(ctx, older, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := store.RenewJobLease(ctx, older, now); err != nil {
		t.Fatal(err)
	}
	wantLease("renewed, then asked to shorten", older, now.Add(2*time.Minute))

	queued, err := store.CreateJob(ctx, Job{OwnerID: owner, DriverID: drv.ID})
	if err != nil {
		t.Fatal(err)
	}

	expired, err := store.ExpireJobs(ctx, now.Add(3*time.Minute), ErrJobLeaseExpired.Error())
	if err != nil || len(expired) != 1 || expired[0].ID != older || expired[0].Status != JobStatusFailed || expired[0].Error != "worker lease expired" || expired[0].FinishedAt == nil {
		t.Fatalf("expired %+v, %v", expired, err)
	}
	if again, err := store.ExpireJobs(ctx, now.Add(3*time.Minute), ErrJobLeaseExpired.Error()); err != nil || len(again) != 0 {
		t.Errorf("expired twice: %+v, %v", again, err)
	}
	if job, _ := store.GetJob(ctx, queued.ID); job.Status != JobStatusQueued {
		t.Errorf("a job nobody claimed has no lease to lose: %+v", job)
	}

	if _, err := store.CompleteJob(ctx, older, JobResult{Text: "late"}, now); !errors.Is(err, ErrJobLeaseExpired) {
		t.Errorf("late result: %v", err)
	}
	if _, err := store.FailJob(ctx, older, "late", now); !errors.Is(err, ErrJobLeaseExpired) {
		t.Errorf("late failure: %v", err)
	}
	if err := store.RenewJobLease(ctx, older, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	wantLease("an expired job", older, now.Add(2*time.Minute))

	if job, err := store.CompleteJob(ctx, newer, JobResult{Text: "done"}, now); err != nil || job.Status != JobStatusCompleted {
		t.Errorf("complete: %+v, %v", job, err)
	}
	if _, err := store.CompleteJob(ctx, newer, JobResult{Text: "again"}, now); !errors.Is(err, ErrJobFinished) {
		t.Errorf("completed twice: %v", err)
	}
	if _, err := store.CompleteJob(ctx, "00000000-0000-7000-8000-000000000000", JobResult{}, now); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("unknown job: %v", err)
	}
	if _, err := store.FailJob(ctx, "not-a-uuid", "x", now); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("malformed id: %v", err)
	}
}
