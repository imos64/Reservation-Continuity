//go:build integration

package tests_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/imos64/Reservation-Continuity/internal/participantapi"
)

type admissionResponse struct {
	receipt    participantapi.Receipt
	location   string
	retryAfter string
}

func submitBooking(t *testing.T, server *httptest.Server, token, key, payload string, wantStatus int) admissionResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/requests", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(&http.Cookie{Name: "rc_session", Value: token})
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("POST /v1/requests: got %d, want %d; body %s", resp.StatusCode, wantStatus, body)
	}
	result := admissionResponse{location: resp.Header.Get("Location"), retryAfter: resp.Header.Get("Retry-After")}
	if resp.StatusCode >= 400 {
		var failure struct{ Error string }
		if err := json.Unmarshal(body, &failure); err != nil || failure.Error == "" {
			t.Fatalf("expected a JSON error, got %s", body)
		}
		return result
	}
	if err := json.Unmarshal(body, &result.receipt); err != nil {
		t.Fatal(err)
	}
	if result.receipt.ID == "" || result.receipt.SessionID == "" || result.receipt.AcceptedAt.IsZero() || result.location != "/v1/requests/"+result.receipt.ID {
		t.Fatalf("receipt or its Location is incomplete: %s %q", body, result.location)
	}
	return result
}

type admissionRows struct {
	receipts, jobs, admissions, events, remaining int
}

func checkAdmissionRows(t *testing.T, db *sql.DB, want admissionRows) {
	t.Helper()
	var got admissionRows
	err := db.QueryRow(`SELECT (SELECT count(*) FROM requests), (SELECT count(*) FROM allocation_jobs),
		(SELECT count(*) FROM request_events WHERE event_type = 'admitted'), (SELECT count(*) FROM request_events),
		(SELECT remaining FROM sessions WHERE id = 'workshop-42')`).Scan(&got.receipts, &got.jobs, &got.admissions, &got.events, &got.remaining)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("database state: got %+v, want %+v", got, want)
	}
}

func acknowledgementCount(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT acknowledgement_count FROM requests WHERE id = $1", id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestBookingAdmission(t *testing.T) {
	db := disposableDatabase(t)
	alice := sessionToken(t, db, "participant-a", 1)
	bob := sessionToken(t, db, "participant-b", 1)
	server := httptest.NewServer(participantapi.NewHandler(participantapi.NewPostgresStore(db)))
	t.Cleanup(server.Close)
	const key = "synthetic-booking-key"
	const workshop = `{"session_id":"workshop-42"}`
	const unknown = `{"session_id":"workshop-missing"}`
	empty := admissionRows{remaining: 1}

	submitBooking(t, server, alice, key, unknown, http.StatusNotFound)
	checkAdmissionRows(t, db, empty)
	for _, table := range []string{"allocation_jobs", "request_events"} {
		t.Run("rollback when "+table+" insert fails", func(t *testing.T) {
			// Both table names are fixed above and exist only in this disposable database.
			if _, err := db.Exec("ALTER TABLE " + table + " ADD CONSTRAINT reject_test_insert CHECK (false)"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.Exec("ALTER TABLE " + table + " DROP CONSTRAINT reject_test_insert"); err != nil {
					t.Error(err)
				}
			})
			result := submitBooking(t, server, alice, key, workshop, http.StatusServiceUnavailable)
			if result.location != "" || result.retryAfter == "" {
				t.Errorf("failed transaction returned Location %q and Retry-After %q", result.location, result.retryAfter)
			}
			checkAdmissionRows(t, db, empty)
		})
	}

	first := submitBooking(t, server, alice, key, workshop, http.StatusAccepted)
	if first.receipt.SessionID != "workshop-42" || first.receipt.State != "pending" || first.receipt.DecidedAt != nil {
		t.Fatalf("new receipt must be pending: %+v", first.receipt)
	}
	onePending := admissionRows{receipts: 1, jobs: 1, admissions: 1, events: 1, remaining: 1}
	checkAdmissionRows(t, db, onePending)
	baseline := acknowledgementCount(t, db, first.receipt.ID)
	// Only JSON representation changes. Both the escaped field name and escaped
	// digit decode to the same field and workshop as the initial submission.
	retry := submitBooking(t, server, alice, key, `{ "session\u005fid" : "workshop-4\u0032" }`, http.StatusAccepted)
	if retry.location != first.location || retry.receipt.State != "pending" || retry.receipt.DecidedAt != nil || !retry.receipt.AcceptedAt.Equal(first.receipt.AcceptedAt) {
		t.Fatalf("matching retry changed the pending receipt: %+v", retry.receipt)
	}
	if count := acknowledgementCount(t, db, first.receipt.ID); count != baseline+1 {
		t.Fatalf("pending replay changed acknowledgement count from %d to %d", baseline, count)
	}
	changed := submitBooking(t, server, alice, key, unknown, http.StatusConflict)
	if changed.location != "" {
		t.Errorf("changed intent returned a receipt location %q", changed.location)
	}
	duplicate := submitBooking(t, server, alice, "another-key", workshop, http.StatusConflict)
	if duplicate.location != first.location {
		t.Errorf("second key returned Location %q, want %q", duplicate.location, first.location)
	}
	checkAdmissionRows(t, db, onePending)

	// A second participant can independently use the same key for the same workshop.
	// Two overlapping submissions for that participant must return the same receipt.
	var second [2]admissionResponse
	t.Run("same key scoped to second participant", func(t *testing.T) {
		for i := range second {
			t.Run(fmt.Sprintf("submission %d", i+1), func(t *testing.T) {
				t.Parallel()
				second[i] = submitBooking(t, server, bob, key, workshop, http.StatusAccepted)
			})
		}
	})
	if second[0].location == "" || second[0].location == first.location || second[0].location != second[1].location ||
		second[0].receipt.State != "pending" || second[1].receipt.State != "pending" {
		t.Fatalf("participant-scoped key returned inconsistent receipts: %+v", second)
	}
	checkAdmissionRows(t, db, admissionRows{receipts: 2, jobs: 2, admissions: 2, events: 2, remaining: 1})
	var linked int
	if err := db.QueryRow(`SELECT count(DISTINCT r.id)
		FROM requests r JOIN allocation_jobs j ON j.request_id = r.id
		JOIN request_events e ON e.request_id = r.id AND e.event_type = 'admitted'
		WHERE r.idempotency_key = $1 AND ((r.id = $2 AND r.participant_id = 'participant-a')
		OR (r.id = $3 AND r.participant_id = 'participant-b'))`, key, first.receipt.ID, second[0].receipt.ID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 2 {
		t.Fatalf("expected a job and admission event linked to each participant's receipt, got %d", linked)
	}

	// Seed the two possible worker outcomes so this test exercises admission
	// against terminal receipts without running a worker.
	_, err := db.Exec(`UPDATE requests SET state = CASE participant_id WHEN 'participant-a' THEN 'confirmed' ELSE 'sold_out' END, decided_at = now();
		DELETE FROM allocation_jobs;
		INSERT INTO request_events (request_id, event_type, actor) SELECT id, state, 'test-worker' FROM requests;
		UPDATE sessions SET remaining = 0 WHERE id = 'workshop-42';`)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		token, state string
		original     admissionResponse
	}{{alice, "confirmed", first}, {bob, "sold_out", second[0]}} {
		t.Run("replay "+p.state+" receipt", func(t *testing.T) {
			prior := acknowledgementCount(t, db, p.original.receipt.ID)
			terminal := submitBooking(t, server, p.token, key, workshop, http.StatusOK)
			if terminal.location != p.original.location || terminal.receipt.State != p.state || terminal.receipt.DecidedAt == nil ||
				!terminal.receipt.AcceptedAt.Equal(p.original.receipt.AcceptedAt) {
				t.Fatalf("terminal retry changed the booking: %+v", terminal.receipt)
			}
			if count := acknowledgementCount(t, db, p.original.receipt.ID); count != prior+1 {
				t.Fatalf("terminal replay changed acknowledgement count from %d to %d", prior, count)
			}
			checkAdmissionRows(t, db, admissionRows{receipts: 2, jobs: 0, admissions: 2, events: 4, remaining: 0})
		})
	}

	t.Run("changed key intent wins when the workshop has a different receipt", func(t *testing.T) {
		if _, err := db.Exec(`INSERT INTO sessions (id, title, starts_at, capacity, remaining)
			VALUES ('workshop-43', 'Another workshop', '2030-07-05 10:00+00', 1, 1)`); err != nil {
			t.Fatal(err)
		}
		const otherWorkshop = `{"session_id":"workshop-43"}`
		other := submitBooking(t, server, alice, "second-workshop-key", otherWorkshop, http.StatusAccepted)
		if other.receipt.SessionID != "workshop-43" || other.location == first.location {
			t.Fatalf("expected a distinct receipt for the second workshop, got %+v", other.receipt)
		}
		conflict := submitBooking(t, server, alice, key, otherWorkshop, http.StatusConflict)
		if conflict.location != "" {
			t.Errorf("changed intent returned another receipt's Location %q", conflict.location)
		}
		var statesMatch bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM requests WHERE id = $1 AND state = 'confirmed')
			AND EXISTS (SELECT FROM requests WHERE id = $2 AND state = 'pending')`,
			first.receipt.ID, other.receipt.ID).Scan(&statesMatch); err != nil {
			t.Fatal(err)
		}
		if !statesMatch {
			t.Error("conflicting submission changed a booking decision")
		}
		checkAdmissionRows(t, db, admissionRows{receipts: 3, jobs: 1, admissions: 3, events: 5, remaining: 0})
	})
}

func TestBookingCommitWarning(t *testing.T) {
	db := disposableDatabase(t)
	token := sessionToken(t, db, "participant-a", 1)
	server := httptest.NewServer(participantapi.NewHandler(participantapi.NewPostgresStore(db)))
	t.Cleanup(server.Close)

	// Emit the warning at COMMIT, after the receipt, job and event inserts have
	// succeeded. PostgreSQL still commits this transaction on the local server.
	_, err := db.Exec(`CREATE FUNCTION test_commit_warning() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE WARNING USING ERRCODE = '01000', MESSAGE = 'canceling wait for synchronous replication due to user request';
			RETURN NULL;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER test_admission_commit_warning AFTER INSERT ON requests
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_commit_warning();`)
	if err != nil {
		t.Fatal(err)
	}
	const key = "uncertain-commit-key"
	const payload = `{"session_id":"workshop-42"}`
	uncertain := submitBooking(t, server, token, key, payload, http.StatusServiceUnavailable)
	if uncertain.location != "" || uncertain.retryAfter == "" {
		t.Fatalf("uncertain commit returned Location %q and Retry-After %q", uncertain.location, uncertain.retryAfter)
	}
	onePending := admissionRows{receipts: 1, jobs: 1, admissions: 1, events: 1, remaining: 1}
	checkAdmissionRows(t, db, onePending)
	var storedID string
	err = db.QueryRow(`SELECT r.id FROM requests r
		JOIN allocation_jobs j ON j.request_id = r.id
		JOIN request_events e ON e.request_id = r.id AND e.event_type = 'admitted'
		WHERE r.participant_id = 'participant-a' AND r.idempotency_key = $1
		AND r.session_id = 'workshop-42' AND r.state = 'pending'`, key).Scan(&storedID)
	if err != nil {
		t.Fatalf("read locally committed booking: %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER test_admission_commit_warning ON requests"); err != nil {
		t.Fatal(err)
	}
	recovered := submitBooking(t, server, token, key, payload, http.StatusAccepted)
	if recovered.receipt.ID != storedID || recovered.receipt.State != "pending" {
		t.Fatalf("wanted stored receipt %s, got %+v", storedID, recovered.receipt)
	}
	checkAdmissionRows(t, db, onePending)
}
