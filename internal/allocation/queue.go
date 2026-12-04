// Package allocation coordinates reservation jobs on the PostgreSQL writer.
package allocation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
)

// Beginner is implemented by both a connection pool and a reserved connection.
type Beginner interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

type Job struct {
	RequestID    string
	SessionID    string
	FailureCount int
}

// Handler uses the supplied transaction for all attempt effects. ProcessNext
// owns commit and rollback. A successful handler decides the receipt and
// removes its job; a TemporaryFailure requests another attempt later.
type Handler func(context.Context, *sql.Tx, Job) error

// Result describes the queue operation observed by this worker. The stored
// receipt is the source of the customer-facing booking outcome.
type Result int

const (
	NoWork Result = iota
	Completed
	Deferred
)

// TemporaryFailure identifies a retryable condition using a stable diagnostic
// category, such as "database_busy". The queue never persists raw errors.
type TemporaryFailure struct {
	Category string
}

func (e *TemporaryFailure) Error() string { return "temporary allocation failure" }

var validCategory = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ProcessNext locks at most one eligible job and runs its handler. On error the
// caller must ignore Result. A commit error leaves the outcome uncertain; the
// queue's next normal poll will observe the database state.
func ProcessNext(ctx context.Context, db Beginner, handle Handler) (Result, error) {
	if handle == nil {
		return NoWork, errors.New("allocation handler is required")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return NoWork, err
	}
	defer tx.Rollback()
	const claim = `SELECT j.request_id, r.session_id, j.failure_count
		FROM public.allocation_jobs j JOIN public.requests r ON r.id = j.request_id
		WHERE r.state = 'pending' AND j.next_attempt_at <= statement_timestamp()
		ORDER BY j.next_attempt_at, j.request_id
		LIMIT 1 FOR UPDATE OF j SKIP LOCKED`
	var job Job
	err = tx.QueryRowContext(ctx, claim).Scan(&job.RequestID, &job.SessionID, &job.FailureCount)
	if errors.Is(err, sql.ErrNoRows) {
		return NoWork, ctx.Err()
	}
	if err != nil {
		return NoWork, err
	}
	// The job lock precedes the savepoint. Undoing a failed attempt keeps
	// that lock until the new retry schedule commits.
	if _, err := tx.ExecContext(ctx, `SET LOCAL synchronous_commit = on; SAVEPOINT allocation_attempt`); err != nil {
		return NoWork, err
	}
	result := Completed
	attemptErr := handle(ctx, tx, job)
	if err := ctx.Err(); err != nil {
		return NoWork, err
	}
	if attemptErr != nil {
		var temporary *TemporaryFailure
		if !errors.As(attemptErr, &temporary) || temporary == nil {
			return NoWork, attemptErr
		}
		if !validCategory.MatchString(temporary.Category) {
			return NoWork, errors.New("invalid allocation retry category")
		}
		if err := deferJob(ctx, tx, job, temporary.Category); err != nil {
			return NoWork, err
		}
		result = Deferred
	} else {
		const finished = `SELECT EXISTS (SELECT FROM public.requests r WHERE r.id = $1
			AND r.state IN ('confirmed', 'sold_out')
			AND NOT EXISTS (SELECT FROM public.allocation_jobs j WHERE j.request_id = r.id))`
		var done bool
		if err := tx.QueryRowContext(ctx, finished, job.RequestID).Scan(&done); err != nil {
			return NoWork, err
		}
		if !done {
			return NoWork, errors.New("allocation handler left the receipt or job unfinished")
		}
	}
	if err := tx.Commit(); err != nil {
		return NoWork, err
	}
	if err := ctx.Err(); err != nil {
		return NoWork, err
	}
	return result, nil
}

func deferJob(ctx context.Context, tx *sql.Tx, job Job, category string) error {
	if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT allocation_attempt`); err != nil {
		return err
	}
	// Cap the exponent before shifting, including when the counter has saturated.
	delaySeconds := min(60, 1<<min(job.FailureCount, 6))
	const schedule = `UPDATE public.allocation_jobs j SET
		failure_count = LEAST(j.failure_count::bigint + 1, 2147483647)::integer,
		last_error_category = $2, next_attempt_at = clock_timestamp() + $3::integer * interval '1 second'
		WHERE j.request_id = $1 AND EXISTS
			(SELECT FROM public.requests r WHERE r.id = j.request_id AND r.state = 'pending')`
	res, err := tx.ExecContext(ctx, schedule, job.RequestID, category, delaySeconds)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("expected one pending job for retry, updated %d", n)
	}
	return nil
}
