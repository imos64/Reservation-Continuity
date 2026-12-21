//go:build integration

package tests_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestAllocationWorkerRecovery(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "allocation-worker")
	build := exec.Command("go", "build", "-o", binary, "../cmd/allocation-worker")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v\n%s", err, out)
	}

	for _, phase := range []string{"before commit", "after commit"} {
		t.Run(phase, func(t *testing.T) {
			db, dsn := disposableDatabaseWithURL(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			// Leave room for an erroneous second deduction to be visible.
			if _, err := db.ExecContext(ctx, "UPDATE sessions SET capacity = 2, remaining = 2 WHERE id = 'workshop-42'"); err != nil {
				t.Fatal(err)
			}
			id := seedAllocationJob(t, ctx, db, "interrupted-worker", "-1 minute")
			initial := readPendingJob(t, ctx, db, id)

			// This non-deferred trigger runs before the DELETE returns to Go.
			// PostgreSQL delivers the notification only if the transaction commits.
			_, err := db.ExecContext(ctx, `CREATE FUNCTION observe_decision() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					IF NOT EXISTS (SELECT FROM requests r JOIN sessions s ON s.id = r.session_id
						JOIN request_events e ON e.request_id = r.id AND e.event_type = r.state
						WHERE r.id = OLD.request_id AND r.state = 'confirmed' AND s.remaining = 1) THEN
						RAISE EXCEPTION 'incomplete booking at interruption point';
					END IF;
					PERFORM pg_advisory_xact_lock(15, 1);
					PERFORM pg_notify('booking_decided', OLD.request_id::text);
					RETURN NULL;
				END $$;
				CREATE TRIGGER observe_worker_delete AFTER DELETE ON allocation_jobs
				FOR EACH ROW EXECUTE FUNCTION observe_decision()`)
			if err != nil {
				t.Fatal(err)
			}
			interruptWorker(t, ctx, db, dsn, binary, id, phase == "before commit")

			if phase == "before commit" {
				// The OS process is gone. Wait for its PostgreSQL backend to
				// roll back and release the job before polling with SKIP LOCKED.
				var released string
				err := db.QueryRowContext(ctx, "SELECT request_id FROM allocation_jobs WHERE request_id = $1 FOR UPDATE", id).Scan(&released)
				if err != nil || released != id {
					t.Fatalf("waiting for the interrupted job: id=%s err=%v", released, err)
				}
				if got := readPendingJob(t, ctx, db, id); got != initial {
					t.Fatalf("interrupted booking changed: got %+v, want %+v", got, initial)
				}
			} else {
				verifyDecision(t, ctx, db, id, "confirmed", 1)
			}

			if _, err := db.ExecContext(ctx, "DROP TRIGGER observe_worker_delete ON allocation_jobs"); err != nil {
				t.Fatal(err)
			}
			replacement := exec.CommandContext(ctx, binary, "-once")
			replacement.Env = append(os.Environ(), "DATABASE_URL="+dsn)
			if out, err := replacement.CombinedOutput(); err != nil {
				t.Fatalf("replacement worker: %v\n%s", err, out)
			}
			verifyDecision(t, ctx, db, id, "confirmed", 1)
		})
	}
}

func interruptWorker(t *testing.T, ctx context.Context, db *sql.DB, dsn, binary, id string, beforeCommit bool) {
	t.Helper()
	var gatePID int
	var poll <-chan time.Time
	var committed <-chan *pq.Notification
	if beforeCommit {
		gate, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback()
		if err := gate.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM pg_advisory_xact_lock(15, 1)").Scan(&gatePID); err != nil {
			t.Fatal(err)
		}
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		poll = ticker.C
	} else {
		listener := pq.NewListener(dsn, time.Second, time.Second, nil)
		defer listener.Close()
		if err := listener.Listen("booking_decided"); err != nil {
			t.Fatal(err)
		}
		committed = listener.Notify
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker := exec.CommandContext(ctx, binary)
	worker.Env = append(os.Environ(), "DATABASE_URL="+dsn)
	var stderr bytes.Buffer
	worker.Stderr = &stderr
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- worker.Wait()
		close(exited)
	}()
	defer func() {
		cancel()
		<-exited
	}()

waiting:
	for {
		select {
		case err := <-exited:
			t.Fatalf("worker exited before interruption: %v\n%s", err, stderr.String())
		case <-ctx.Done():
			t.Fatalf("waiting for worker decision: %v", ctx.Err())
		case event := <-committed:
			if event == nil || event.Extra != id {
				t.Fatalf("unexpected commit notification for receipt %s: %+v", id, event)
			}
			break waiting
		case <-poll:
			var blocked bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks
				WHERE locktype = 'advisory' AND NOT granted AND $1 = ANY(pg_blocking_pids(pid)))`, gatePID).Scan(&blocked)
			if err != nil {
				t.Fatal(err)
			}
			if blocked {
				break waiting
			}
		}
	}
	if err := worker.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err == nil || ctx.Err() != nil || worker.ProcessState.ExitCode() != -1 {
		t.Fatalf("expected a killed worker: exit=%v context=%v\n%s", err, ctx.Err(), stderr.String())
	}
}
