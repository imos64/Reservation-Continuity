//go:build integration

package tests_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/imos64/Reservation-Continuity/internal/allocation"
	"github.com/lib/pq"
)

func verifyDecision(t *testing.T, ctx context.Context, db *sql.DB, id, wantState string, wantRemaining int) {
	t.Helper()
	const query = `SELECT r.state, s.remaining, r.decided_at >= r.accepted_at,
		(SELECT count(*) FROM request_events WHERE request_id = r.id),
		(SELECT count(*) FROM request_events WHERE request_id = r.id AND event_type = 'admitted'),
		(SELECT count(*) FROM request_events WHERE request_id = r.id AND event_type = r.state
			AND occurred_at = r.decided_at AND actor = 'allocation-worker'),
		(SELECT count(*) FROM allocation_jobs WHERE request_id = r.id)
		FROM requests r JOIN sessions s ON s.id = r.session_id WHERE r.id = $1`
	var state string
	var dated bool
	var remaining, events, admitted, decided, jobs int
	if err := db.QueryRowContext(ctx, query, id).Scan(&state, &remaining, &dated, &events, &admitted, &decided, &jobs); err != nil {
		t.Fatal(err)
	}
	if state != wantState || remaining != wantRemaining || !dated || events != 2 || admitted != 1 || decided != 1 || jobs != 0 {
		t.Fatalf("receipt %s: state=%s remaining=%d dated=%t events=%d admissions=%d matching decisions=%d jobs=%d; want %s, %d, true, 2, 1, 1, 0",
			id, state, remaining, dated, events, admitted, decided, jobs, wantState, wantRemaining)
	}
}

func TestAllocationDecision(t *testing.T) {
	t.Run("available seats and sold-out receipts", func(t *testing.T) {
		db := disposableDatabase(t)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, `UPDATE sessions SET capacity = 2, remaining = 2 WHERE id = 'workshop-42';
			INSERT INTO sessions (id, title, starts_at, capacity, remaining) VALUES ('other', 'Other workshop', now(), 4, 4)`); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, booking := range []struct {
			participant string
			state       string
			remaining   int
		}{{"first", "confirmed", 1}, {"second", "confirmed", 0}, {"third", "sold_out", 0}} {
			id := seedAllocationJob(t, ctx, db, booking.participant, "-1 minute")
			result, err := allocation.ProcessNext(ctx, db, allocation.Decide)
			if err != nil || result != allocation.Completed {
				t.Fatalf("process booking for %s: result=%v err=%v", booking.participant, result, err)
			}
			verifyDecision(t, ctx, db, id, booking.state, booking.remaining)
			ids = append(ids, id)
		}
		result, err := allocation.ProcessNext(ctx, db, allocation.Decide)
		if err != nil || result != allocation.NoWork {
			t.Fatalf("poll after deciding all bookings: result=%v err=%v", result, err)
		}
		verifyDecision(t, ctx, db, ids[0], "confirmed", 0)
		verifyDecision(t, ctx, db, ids[1], "confirmed", 0)
		verifyDecision(t, ctx, db, ids[2], "sold_out", 0)
		var other int
		if err := db.QueryRowContext(ctx, "SELECT remaining FROM sessions WHERE id = 'other'").Scan(&other); err != nil || other != 4 {
			t.Fatalf("unrelated workshop: remaining=%d err=%v", other, err)
		}
	})

	t.Run("commit failure restores the entire booking", func(t *testing.T) {
		db := disposableDatabase(t)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		id := seedAllocationJob(t, ctx, db, "rollback", "-1 minute")
		before := readPendingJob(t, ctx, db, id)
		// Fail at commit only after observing all four effects inside the worker's
		// transaction. The triggering database is disposable and test-local.
		_, err := db.ExecContext(ctx, `CREATE FUNCTION reject_completed_booking() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF EXISTS (SELECT FROM requests r JOIN sessions s ON s.id = r.session_id
					JOIN request_events e ON e.request_id = r.id AND e.event_type = r.state AND e.occurred_at = r.decided_at
					WHERE r.id = OLD.request_id AND r.state = 'confirmed' AND s.remaining = 0
					AND NOT EXISTS (SELECT FROM allocation_jobs WHERE request_id = r.id)) THEN
					RAISE EXCEPTION 'synthetic commit failure' USING ERRCODE = 'P0001';
				END IF;
				RAISE EXCEPTION 'incomplete decision before commit' USING ERRCODE = 'P0002';
			END $$;
			CREATE CONSTRAINT TRIGGER reject_booking_commit AFTER DELETE ON allocation_jobs
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_completed_booking()`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = allocation.ProcessNext(ctx, db, allocation.Decide)
		var dbErr *pq.Error
		if !errors.As(err, &dbErr) || dbErr.Code != "P0001" {
			t.Fatalf("expected the database to reject the completed transaction: %v", err)
		}
		if after := readPendingJob(t, ctx, db, id); after != before {
			t.Fatalf("failed commit changed the booking: before=%+v after=%+v", before, after)
		}
		if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_booking_commit ON allocation_jobs"); err != nil {
			t.Fatal(err)
		}
		result, err := allocation.ProcessNext(ctx, db, allocation.Decide)
		if err != nil || result != allocation.Completed {
			t.Fatalf("retry after rollback: result=%v err=%v", result, err)
		}
		verifyDecision(t, ctx, db, id, "confirmed", 0)
	})

	t.Run("temporary database error defers the decision", func(t *testing.T) {
		db := disposableDatabase(t)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		id := seedAllocationJob(t, ctx, db, "defer", "-1 minute")
		before := readPendingJob(t, ctx, db, id)
		_, err := db.ExecContext(ctx, `CREATE FUNCTION simulate_lock_timeout() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic lock timeout' USING ERRCODE = '55P03'; END $$;
			CREATE TRIGGER delay_decision BEFORE INSERT ON request_events
			FOR EACH ROW EXECUTE FUNCTION simulate_lock_timeout()`)
		if err != nil {
			t.Fatal(err)
		}
		result, err := allocation.ProcessNext(ctx, db, allocation.Decide)
		if err != nil || result != allocation.Deferred {
			t.Fatalf("retryable decision failure: result=%v err=%v", result, err)
		}
		after := readPendingJob(t, ctx, db, id)
		if after.failures != 1 || after.category != "database_busy" || !after.due.After(before.due) ||
			after.state != "pending" || after.stock != 1 || after.events != 1 {
			t.Fatalf("temporary error left unexpected booking state: %+v", after)
		}
	})
}
