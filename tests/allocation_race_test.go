//go:build integration

package tests_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/imos64/Reservation-Continuity/internal/allocation"
)

func TestAllocationLastSeat(t *testing.T) {
	db := disposableDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	first := seedAllocationJob(t, ctx, db, "last-seat-a", "-1 minute")
	second := seedAllocationJob(t, ctx, db, "last-seat-b", "-1 minute")

	// Hold the workshop row, leaving both jobs free to be claimed. Neither
	// decision can finish until both workers have reached the inventory update.
	gate, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	var capacity, remaining int
	err = gate.QueryRowContext(ctx, `SELECT capacity, remaining FROM sessions
		WHERE id = 'workshop-42' FOR UPDATE`).Scan(&capacity, &remaining)
	if err != nil || capacity != 1 || remaining != 1 {
		t.Fatalf("expected one available seat: capacity=%d remaining=%d err=%v", capacity, remaining, err)
	}

	done := make(chan error, 2)
	var pids [2]int
	for i := range pids {
		worker, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { worker.Close() })
		if err := worker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pids[i]); err != nil {
			t.Fatal(err)
		}
		go func() {
			result, err := allocation.ProcessNext(ctx, worker, allocation.Decide)
			if err == nil && result != allocation.Completed {
				err = fmt.Errorf("expected a completed decision, got %v", result)
			}
			done <- err
		}()
	}

	// PostgreSQL may queue the second worker behind the first row waiter.
	// Observe both blocked backends instead of assuming a scheduling order.
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("worker returned before both updates contended: %v", err)
		case <-ctx.Done():
			t.Fatalf("waiting for both inventory updates: %v", ctx.Err())
		case <-tick.C:
		}
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT cardinality(pg_blocking_pids($1)) > 0
			AND cardinality(pg_blocking_pids($2)) > 0`, pids[0], pids[1]).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
	}
	if err := gate.Rollback(); err != nil {
		t.Fatal(err)
	}
	for range pids {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	// Either participant may win. Match the two outcomes to the original IDs.
	var confirmed, soldOut string
	var jobs int
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT id FROM requests WHERE state = 'confirmed'),
		(SELECT id FROM requests WHERE state = 'sold_out'),
		(SELECT count(*) FROM allocation_jobs)`).Scan(&confirmed, &soldOut, &jobs)
	if err != nil {
		t.Fatalf("expected exactly one confirmed and one sold-out receipt: %v", err)
	}
	if jobs != 0 || !((confirmed == first && soldOut == second) || (confirmed == second && soldOut == first)) {
		t.Fatalf("original receipts %s and %s: confirmed=%s sold_out=%s jobs=%d", first, second, confirmed, soldOut, jobs)
	}
	verifyDecision(t, ctx, db, confirmed, "confirmed", 0)
	verifyDecision(t, ctx, db, soldOut, "sold_out", 0)
}
