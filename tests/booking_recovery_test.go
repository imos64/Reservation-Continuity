//go:build integration

package tests_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/imos64/Reservation-Continuity/internal/participantapi"
)

type bookingCall struct {
	response *http.Response
	receipt  participantapi.Receipt
	err      error
}

// Each call has its own client and connection. A dropped POST must be visible
// to the caller instead of being retried on a reused keep-alive connection.
func startBooking(ctx context.Context, address, token, key string) <-chan bookingCall {
	done := make(chan bookingCall, 1)
	go func() {
		var call bookingCall
		defer func() { done <- call }()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, address+"/v1/requests", strings.NewReader(`{"session_id":"workshop-42"}`))
		if err != nil {
			call.err = err
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(&http.Cookie{Name: "rc_session", Value: token})
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		call.response, call.err = client.Do(req)
		if call.err == nil {
			defer call.response.Body.Close()
			call.err = json.NewDecoder(call.response.Body).Decode(&call.receipt)
		}
	}()
	return done
}

func awaitBooking(t *testing.T, ctx context.Context, done <-chan bookingCall) bookingCall {
	t.Helper()
	select {
	case call := <-done:
		return call
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return bookingCall{}
	}
}

func checkRecoveredCalls(t *testing.T, ctx context.Context, id string, calls ...<-chan bookingCall) string {
	t.Helper()
	for _, done := range calls {
		call := awaitBooking(t, ctx, done)
		if call.err != nil {
			t.Fatal(call.err)
		}
		if id == "" {
			id = call.receipt.ID
		}
		if id == "" || call.response.StatusCode != http.StatusAccepted || call.response.Header.Get("Location") != "/v1/requests/"+id ||
			call.receipt.ID != id || call.receipt.SessionID != "workshop-42" || call.receipt.State != "pending" || call.receipt.DecidedAt != nil {
			t.Fatalf("unexpected recovery: status %d, Location %q, receipt %+v", call.response.StatusCode, call.response.Header.Get("Location"), call.receipt)
		}
	}
	return id
}

func committedPendingID(t *testing.T, ctx context.Context, observer *sql.Conn, key string) string {
	t.Helper()
	var id string
	var rows admissionRows
	err := observer.QueryRowContext(ctx, `SELECT r.id, (SELECT count(*) FROM requests),
		(SELECT count(*) FROM allocation_jobs WHERE request_id = r.id AND next_attempt_at <= now()),
		(SELECT count(*) FROM request_events WHERE request_id = r.id AND event_type = 'admitted'),
		(SELECT count(*) FROM request_events), s.remaining
		FROM requests r JOIN sessions s ON s.id = r.session_id
		WHERE r.participant_id = 'participant-a' AND r.idempotency_key = $1 AND s.id = 'workshop-42'
		AND r.state = 'pending' AND r.decided_at IS NULL`, key).Scan(&id, &rows.receipts, &rows.jobs, &rows.admissions, &rows.events, &rows.remaining)
	if err != nil {
		t.Fatalf("read committed pending booking: %v", err)
	}
	want := admissionRows{receipts: 1, jobs: 1, admissions: 1, events: 1, remaining: 1}
	if rows != want {
		t.Fatalf("committed state: got %+v, want %+v", rows, want)
	}
	return id
}

func TestBookingRecovery(t *testing.T) {
	setup := func(t *testing.T) (*sql.DB, string, http.Handler) {
		t.Helper()
		db := disposableDatabase(t)
		return db, sessionToken(t, db, "participant-a", 1), participantapi.NewHandler(participantapi.NewPostgresStore(db))
	}
	t.Run("response lost after commit", func(t *testing.T) {
		db, token, handler := setup(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// Reserve this connection before the first POST so it cannot be the
		// backend that commits the booking under observation.
		observer, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer observer.Close()
		api := httptest.NewServer(handler)
		t.Cleanup(api.Close)
		target, err := url.Parse(api.URL)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		upstream := make(chan *http.Response, 1)
		drop := make(chan struct{})
		proxy.ModifyResponse = func(resp *http.Response) error {
			upstream <- resp
			select {
			case <-drop:
			case <-ctx.Done():
			}
			return errors.New("drop committed response")
		}
		proxy.ErrorHandler = func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) }
		edge := httptest.NewServer(proxy)
		t.Cleanup(edge.Close)

		const key = "post-commit-lost-reply"
		lost := startBooking(ctx, edge.URL, token, key)
		var original *http.Response
		select {
		case original = <-upstream:
		case early := <-lost:
			t.Fatalf("client ended before the API replied: %v", early.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		// The real API replied to the proxy; the downstream socket has received
		// no headers. An independent SQL query must already see the entire booking.
		id := committedPendingID(t, ctx, observer, key)
		if original.StatusCode != http.StatusAccepted || original.Header.Get("Location") != "/v1/requests/"+id {
			t.Fatalf("unexpected original response: %s, Location %q", original.Status, original.Header.Get("Location"))
		}
		close(drop)
		failed := awaitBooking(t, ctx, lost)
		var transportErr *url.Error
		if failed.response != nil || !errors.As(failed.err, &transportErr) || ctx.Err() != nil {
			t.Fatalf("wanted a dropped connection with no HTTP response, got response %v, error %v", failed.response, failed.err)
		}

		// Both independent replay clients must be inside the HTTP server before
		// either is allowed to proceed to the real booking handler.
		arrived := make(chan struct{}, 2)
		release := make(chan struct{})
		replays := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrived <- struct{}{}
			select {
			case <-release:
				handler.ServeHTTP(w, r)
			case <-ctx.Done():
			}
		}))
		t.Cleanup(replays.Close)
		a, b := startBooking(ctx, replays.URL, token, key), startBooking(ctx, replays.URL, token, key)
		for i := 0; i < 2; i++ {
			select {
			case <-arrived:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		close(release)
		checkRecoveredCalls(t, ctx, id, a, b)
		if committedPendingID(t, ctx, observer, key) != id {
			t.Fatal("replay replaced the original receipt")
		}
	})

	t.Run("concurrent original submissions contend in PostgreSQL", func(t *testing.T) {
		db, token, handler := setup(t)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		observer, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer observer.Close()
		api := httptest.NewServer(handler)
		t.Cleanup(api.Close)
		// Hold the first INSERT at COMMIT while it still owns the unique key.
		_, err = db.ExecContext(ctx, `CREATE FUNCTION hold_booking_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN PERFORM pg_advisory_xact_lock(11, 1); RETURN NULL; END; $$;
			CREATE CONSTRAINT TRIGGER hold_first_booking AFTER INSERT ON requests DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW EXECUTE FUNCTION hold_booking_commit();`)
		if err != nil {
			t.Fatal(err)
		}
		gate, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer gate.Rollback()
		var gatePID int
		if err := gate.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM pg_advisory_xact_lock(11, 1)").Scan(&gatePID); err != nil {
			t.Fatal(err)
		}
		const key = "same-key-original-submissions"
		a, b := startBooking(ctx, api.URL, token, key), startBooking(ctx, api.URL, token, key)
		// No timing assumption: release only after PostgreSQL reports that the
		// losing transaction waits on the transaction ID of the blocked winner.
		for {
			var competing bool
			err := observer.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT FROM pg_locks winner JOIN pg_locks loser ON winner.pid = ANY(pg_blocking_pids(loser.pid))
				WHERE winner.locktype = 'advisory' AND NOT winner.granted AND $1 = ANY(pg_blocking_pids(winner.pid))
				AND loser.locktype = 'transactionid' AND NOT loser.granted)`, gatePID).Scan(&competing)
			if err != nil {
				t.Fatalf("wait for concurrent booking transactions: %v", err)
			}
			if competing {
				break
			}
		}
		if err := gate.Rollback(); err != nil {
			t.Fatal(err)
		}
		id := checkRecoveredCalls(t, ctx, "", a, b)
		if stored := committedPendingID(t, ctx, observer, key); stored != id {
			t.Fatalf("clients received %s but PostgreSQL stored %s", id, stored)
		}
	})
}
