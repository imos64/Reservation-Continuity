//go:build integration

package tests_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/imos64/Reservation-Continuity/internal/allocation"
)

func seedAllocationJob(t *testing.T, ctx context.Context, db *sql.DB, participant, dueOffset string) string {
	t.Helper()
	var id string
	err := db.QueryRowContext(ctx, `WITH participant AS (
		INSERT INTO participants (id) VALUES ($1) RETURNING id
	), receipt AS (
		INSERT INTO requests (participant_id, session_id, idempotency_key, payload_hash)
		SELECT id, 'workshop-42', 'synthetic-key', 'synthetic-hash' FROM participant RETURNING id
	), history AS (
		INSERT INTO request_events (request_id, event_type, actor) SELECT id, 'admitted', $1 FROM receipt
	)
	INSERT INTO allocation_jobs (request_id, next_attempt_at)
	SELECT id, clock_timestamp() + $2::interval FROM receipt RETURNING request_id`, participant, dueOffset).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type pendingJob struct {
	due      time.Time
	failures int
	category string
	state    string
	stock    int
	events   int
}

func readPendingJob(t *testing.T, ctx context.Context, db *sql.DB, id string) pendingJob {
	t.Helper()
	var p pendingJob
	err := db.QueryRowContext(ctx, `SELECT j.next_attempt_at, j.failure_count, coalesce(j.last_error_category, ''),
		r.state, s.remaining, (SELECT count(*) FROM request_events WHERE request_id = r.id)
		FROM allocation_jobs j JOIN requests r ON r.id = j.request_id JOIN sessions s ON s.id = r.session_id
		WHERE j.request_id = $1`, id).Scan(&p.due, &p.failures, &p.category, &p.state, &p.stock, &p.events)
	if err != nil {
		t.Fatal(err)
	}
	p.due = p.due.UTC() // Compare instants across database connections and time zones.
	return p
}

func TestAllocationQueue(t *testing.T) {
	unexpected := func(_ context.Context, _ *sql.Tx, job allocation.Job) error {
		return fmt.Errorf("unexpected callback for job %s", job.RequestID)
	}

	t.Run("workers skip locked and future jobs", func(t *testing.T) {
		db := disposableDatabase(t)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		// A fixed, already sold-out workshop lets the test handler record an
		// outcome without implementing the seat allocation algorithm.
		if _, err := db.ExecContext(ctx, "UPDATE sessions SET capacity = 0, remaining = 0 WHERE id = 'workshop-42'"); err != nil {
			t.Fatal(err)
		}
		first := seedAllocationJob(t, ctx, db, "queue-first", "-2 hours")
		second := seedAllocationJob(t, ctx, db, "queue-second", "-1 hour")
		future := seedAllocationJob(t, ctx, db, "queue-future", "1 day")
		workerA, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { workerA.Close() })
		workerB, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { workerB.Close() })

		type heldClaim struct {
			job allocation.Job
			xid string
		}
		claimed := make(chan heldClaim, 1)
		release := make(chan struct{})
		finished := make(chan error, 1)
		interrupted := errors.New("worker A interrupted")
		go func() {
			_, err := allocation.ProcessNext(ctx, workerA, func(ctx context.Context, tx *sql.Tx, job allocation.Job) error {
				claim := heldClaim{job: job}
				if err := tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::xid::text").Scan(&claim.xid); err != nil {
					return err
				}
				claimed <- claim
				select {
				case <-release:
					return interrupted
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			finished <- err
		}()
		var claim heldClaim
		select {
		case claim = <-claimed:
		case err := <-finished:
			t.Fatalf("worker A returned before the callback: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		// These are freshly inserted rows. PostgreSQL records the row locker's
		// transaction ID in xmax, which B can read without taking the lock.
		var locker string
		if err := workerB.QueryRowContext(ctx, "SELECT xmax::text FROM allocation_jobs WHERE request_id = $1", first).Scan(&locker); err != nil {
			t.Fatal(err)
		}
		if claim.job.RequestID != first || claim.job.SessionID != "workshop-42" || claim.job.FailureCount != 0 || locker != claim.xid {
			t.Fatalf("oldest due job %s should be held by callback tx %s; got job %+v, row locker %s", first, claim.xid, claim.job, locker)
		}
		result, err := allocation.ProcessNext(ctx, workerB, func(ctx context.Context, tx *sql.Tx, job allocation.Job) error {
			if job.RequestID != second {
				return fmt.Errorf("worker B got %s, want %s", job.RequestID, second)
			}
			_, err := tx.ExecContext(ctx, `WITH finished AS (
				UPDATE requests SET state = 'sold_out', decided_at = now() WHERE id = $1 RETURNING id
			), history AS (
				INSERT INTO request_events (request_id, event_type, actor) SELECT id, 'sold_out', 'test-worker' FROM finished
			) DELETE FROM allocation_jobs USING finished WHERE request_id = finished.id`, job.RequestID)
			return err
		})
		if err != nil || result != allocation.Completed {
			t.Fatalf("worker B did not complete the other due job: %v, %v", result, err)
		}
		result, err = allocation.ProcessNext(ctx, workerB, unexpected)
		if err != nil || result != allocation.NoWork {
			t.Fatalf("only locked and future jobs remained: got %v, %v", result, err)
		}
		close(release)
		select {
		case err := <-finished:
			if !errors.Is(err, interrupted) {
				t.Fatalf("interrupted worker returned %v", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		_, err = allocation.ProcessNext(ctx, workerB, func(_ context.Context, _ *sql.Tx, job allocation.Job) error {
			if job.RequestID != first {
				return fmt.Errorf("expected released job %s, got %s", first, job.RequestID)
			}
			return interrupted
		})
		if !errors.Is(err, interrupted) {
			t.Fatalf("worker B could not reclaim the released job: %v", err)
		}
		for _, id := range []string{first, future} {
			p := readPendingJob(t, ctx, db, id)
			if p.state != "pending" || p.failures != 0 || p.events != 1 {
				t.Fatalf("job %s changed: %+v", id, p)
			}
		}
	})

	t.Run("retry schedule and rollback", func(t *testing.T) {
		db := disposableDatabase(t)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		id := seedAllocationJob(t, ctx, db, "queue-retry", "-1 hour")
		initial := readPendingJob(t, ctx, db, id)
		partial := func(ctx context.Context, tx *sql.Tx, job allocation.Job) error {
			_, err := tx.ExecContext(ctx, `WITH seat AS (
				UPDATE sessions SET remaining = remaining - 1 WHERE id = $1 RETURNING id
			) INSERT INTO request_events (request_id, event_type, actor)
			SELECT $2, 'uncommitted', 'test-worker' FROM seat`, job.SessionID, job.RequestID)
			return err
		}
		for _, cancelAttempt := range []bool{false, true} {
			attempt, stop := context.WithCancel(ctx)
			wantErr := errors.New("unexpected worker failure")
			if cancelAttempt {
				wantErr = context.Canceled
			}
			_, err := allocation.ProcessNext(attempt, db, func(ctx context.Context, tx *sql.Tx, job allocation.Job) error {
				if err := partial(ctx, tx, job); err != nil {
					return err
				}
				if cancelAttempt {
					stop()
				}
				return wantErr
			})
			stop()
			if !errors.Is(err, wantErr) {
				t.Fatalf("got %v, want %v", err, wantErr)
			}
			if p := readPendingJob(t, ctx, db, id); p != initial {
				t.Fatalf("unexpected failure changed booking: got %+v, want %+v", p, initial)
			}
		}
		_, err := allocation.ProcessNext(ctx, db, func(context.Context, *sql.Tx, allocation.Job) error { return nil })
		if err == nil {
			t.Fatal("a no-op callback reported success for a pending receipt")
		}
		if p := readPendingJob(t, ctx, db, id); p != initial {
			t.Fatalf("no-op callback changed booking: got %+v, want %+v", p, initial)
		}
		const maxFailures = 1<<31 - 1 // allocation_jobs.failure_count is a PostgreSQL integer.
		for _, retry := range []struct {
			prior, next int
			delay       time.Duration
		}{{0, 1, time.Second}, {1, 2, 2 * time.Second}, {maxFailures, maxFailures, time.Minute}} {
			switch retry.prior {
			case 1:
				// Let the actual first backoff expire on the database clock. The
				// second call must pick up the same job on its original schedule.
				if _, err := db.ExecContext(ctx, "SELECT pg_sleep_until(next_attempt_at) FROM allocation_jobs WHERE request_id = $1", id); err != nil {
					t.Fatal(err)
				}
			case maxFailures:
				// Prepare the failure ceiling without waiting for thousands of retries.
				if _, err := db.ExecContext(ctx, "UPDATE allocation_jobs SET next_attempt_at = clock_timestamp(), failure_count = $2 WHERE request_id = $1", id, retry.prior); err != nil {
					t.Fatal(err)
				}
			}
			var before, after time.Time
			if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&before); err != nil {
				t.Fatal(err)
			}
			result, err := allocation.ProcessNext(ctx, db, func(ctx context.Context, tx *sql.Tx, job allocation.Job) error {
				if job.RequestID != id || job.FailureCount != retry.prior {
					return fmt.Errorf("unexpected retry job: %+v", job)
				}
				if err := partial(ctx, tx, job); err != nil {
					return err
				}
				_, fault := tx.ExecContext(ctx, `DO $$ BEGIN RAISE EXCEPTION 'synthetic backend details' USING ERRCODE = '40001'; END $$;`)
				if fault == nil {
					return errors.New("expected a database failure")
				}
				return fmt.Errorf("%v: %w", fault, &allocation.TemporaryFailure{Category: "database_busy"})
			})
			if err != nil || result != allocation.Deferred {
				t.Fatalf("database failure was not deferred: got %v, %v", result, err)
			}
			p := readPendingJob(t, ctx, db, id)
			if err := db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&after); err != nil {
				t.Fatal(err)
			}
			if p.failures != retry.next || p.category != "database_busy" || p.due.Before(before.Add(retry.delay)) || p.due.After(after.Add(retry.delay)) ||
				p.state != "pending" || p.stock != initial.stock || p.events != initial.events {
				t.Fatalf("retry should retain only the safe category, count and %s backoff; got %+v", retry.delay, p)
			}
		}
		// The capped schedule lies beyond this test's context deadline. Check it
		// is excluded, then make it due in SQL and prove it can be picked up again.
		result, err := allocation.ProcessNext(ctx, db, unexpected)
		if err != nil || result != allocation.NoWork {
			t.Fatalf("deferred job was picked up early: %v, %v", result, err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE allocation_jobs SET next_attempt_at = clock_timestamp() WHERE request_id = $1", id); err != nil {
			t.Fatal(err)
		}
		pickedUp := errors.New("scheduled retry picked up")
		_, err = allocation.ProcessNext(ctx, db, func(_ context.Context, _ *sql.Tx, job allocation.Job) error {
			if job.RequestID != id || job.FailureCount != maxFailures {
				return fmt.Errorf("wrong scheduled retry: %+v", job)
			}
			return pickedUp
		})
		if !errors.Is(err, pickedUp) {
			t.Fatalf("job did not become eligible again: %v", err)
		}
	})
}
