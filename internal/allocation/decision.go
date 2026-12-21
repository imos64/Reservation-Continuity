package allocation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"
)

// Decide is the booking handler for ProcessNext. The queue holds the job lock
// and owns the transaction, including its commit and any retry scheduling.
func Decide(ctx context.Context, tx *sql.Tx, job Job) error {
	// Competing workers serialize on the session row. Under READ COMMITTED,
	// PostgreSQL rechecks remaining > 0 after waiting for another update.
	const decision = `WITH seat AS (
		UPDATE public.sessions SET remaining = remaining - 1
		WHERE id = $2 AND remaining > 0 RETURNING id
	), receipt AS (
		UPDATE public.requests SET
			state = CASE WHEN EXISTS (SELECT FROM seat) THEN 'confirmed' ELSE 'sold_out' END,
			decided_at = clock_timestamp()
		WHERE id = $1 AND session_id = $2 AND state = 'pending'
		RETURNING id, state, decided_at
	), history AS (
		INSERT INTO public.request_events (request_id, event_type, occurred_at, actor)
		SELECT id, state, decided_at, 'allocation-worker' FROM receipt RETURNING request_id
	)
	DELETE FROM public.allocation_jobs j USING history WHERE j.request_id = history.request_id`
	result, err := tx.ExecContext(ctx, decision, job.RequestID, job.SessionID)
	if err != nil {
		var dbErr *pq.Error
		if errors.As(err, &dbErr) {
			switch dbErr.Code {
			case "40001", "40P01", "55P03": // Serialization failure, deadlock, or lock timeout.
				return &TemporaryFailure{Category: "database_busy"}
			}
		}
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("expected to finish one pending allocation job, removed %d", n)
	}
	return nil
}
