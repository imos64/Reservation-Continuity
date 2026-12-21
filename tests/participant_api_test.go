//go:build integration

package tests_test

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imos64/Reservation-Continuity/internal/participantapi"
	_ "github.com/lib/pq"
)

func disposableDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, _ := disposableDatabaseWithURL(t)
	return db
}

// Subprocess tests need the same disposable database as the parent test.
func disposableDatabaseWithURL(t *testing.T) (*sql.DB, string) {
	t.Helper()
	controlURL, err := url.Parse(os.Getenv("RC_TEST_DATABASE_URL"))
	if err != nil || (controlURL.Scheme != "postgres" && controlURL.Scheme != "postgresql") {
		t.Fatal("set RC_TEST_DATABASE_URL to a local PostgreSQL control database URL")
	}
	host := controlURL.Hostname()
	if host != "localhost" && !net.ParseIP(host).IsLoopback() {
		t.Fatal("RC_TEST_DATABASE_URL must use localhost or a loopback IP address")
	}
	for _, key := range []string{"dbname", "host", "hostaddr", "service", "servicefile", "sslpassword"} {
		if controlURL.Query().Has(key) {
			t.Fatalf("RC_TEST_DATABASE_URL must specify the target directly, without the %q parameter", key)
		}
	}
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Fatal("the PostgreSQL integration test requires psql on PATH")
	}
	control, err := sql.Open("postgres", controlURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { control.Close() })
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("rc_participant_api_%x", suffix)
	if _, err := control.Exec("CREATE DATABASE " + name + " TEMPLATE template0"); err != nil {
		t.Fatalf("create disposable test database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := control.Exec("DROP DATABASE " + name); err != nil {
			t.Errorf("drop test database %s: %v", name, err)
		}
	})
	testURL := *controlURL
	testURL.Path, testURL.RawPath = "/"+name, ""
	db, err := sql.Open("postgres", testURL.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var connected string
	if err := db.QueryRow("SELECT current_database()").Scan(&connected); err != nil || connected != name {
		t.Fatalf("verify disposable database before setup: connected to %q, error %v", connected, err)
	}
	// psql accepts a URI as --dbname, but PGDATABASE alone expects a database
	// name. Keep the password out of the command line in either URI spelling.
	psqlURL := testURL
	password, hasPassword := psqlURL.User.Password()
	if psqlURL.User != nil {
		psqlURL.User = url.User(psqlURL.User.Username())
	}
	params := psqlURL.Query()
	if params.Has("password") {
		password, hasPassword = params.Get("password"), true
		params.Del("password")
		psqlURL.RawQuery = params.Encode()
	}
	setup := exec.Command(psql, "-X", "-w", "--set=ON_ERROR_STOP=on", "--dbname="+psqlURL.String(), "--file="+filepath.Join("..", "db", "setup.sql"))
	if hasPassword {
		setup.Env = append(os.Environ(), "PGPASSWORD="+password)
	}
	if output, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("apply repository migrations: %v\n%s", err, output)
	}
	return db, testURL.String()
}

func sessionToken(t *testing.T, db *sql.DB, participant string, hours int) string {
	t.Helper()
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw[:])
	_, err := db.Exec(`INSERT INTO participant_sessions (token_digest, participant_id, expires_at)
		VALUES ($1, $2, now() + $3::integer * interval '1 hour')`, digest[:], participant, hours)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

func seedReceipt(t *testing.T, db *sql.DB, participant, state string) string {
	t.Helper()
	var id string
	err := db.QueryRow(`INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash, state, decided_at)
		VALUES ('workshop-42', $1, 'synthetic-key', 'synthetic-hash', $2, now()) RETURNING id`, participant, state).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestParticipantAPI(t *testing.T) {
	db := disposableDatabase(t)
	alice := sessionToken(t, db, "participant-a", 1)
	bob := sessionToken(t, db, "participant-b", 1)
	expired := sessionToken(t, db, "participant-a", -1)
	firstID := seedReceipt(t, db, "participant-a", "confirmed")
	secondID := seedReceipt(t, db, "participant-b", "sold_out")
	if _, err := db.Exec("UPDATE sessions SET remaining = 0 WHERE id = 'workshop-42'"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(participantapi.NewHandler(participantapi.NewPostgresStore(db)))
	t.Cleanup(server.Close)

	get := func(t *testing.T, path, cookie, claimedParticipant string, wantStatus int) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "rc_session", Value: cookie})
		}
		if claimedParticipant != "" {
			req.Header.Set("X-Participant-ID", claimedParticipant)
			query := req.URL.Query()
			query.Set("participant_id", claimedParticipant)
			req.URL.RawQuery = query.Encode()
		}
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
			t.Fatalf("GET %s: got %d, want %d; body %s", path, resp.StatusCode, wantStatus, body)
		}
		if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
			t.Errorf("GET %s: participant response allows storage", path)
		}
		if !json.Valid(body) {
			t.Fatalf("GET %s: expected JSON, got %s", path, body)
		}
		return string(body)
	}

	t.Run("verified participants see workshop capacity", func(t *testing.T) {
		for _, token := range []string{alice, bob} {
			body := get(t, "/v1/sessions", token, "", http.StatusOK)
			var workshops []struct {
				ID        string `json:"id"`
				Capacity  int    `json:"capacity"`
				Remaining *int   `json:"remaining"`
			}
			if err := json.Unmarshal([]byte(body), &workshops); err != nil {
				t.Fatal(err)
			}
			if len(workshops) != 1 || workshops[0].ID != "workshop-42" || workshops[0].Capacity != 1 || workshops[0].Remaining == nil || *workshops[0].Remaining != 0 {
				t.Fatalf("unexpected workshop inventory: %s", body)
			}
		}
	})

	for _, p := range []struct{ name, token, id, state, otherID, otherParticipant string }{
		{"participant-a", alice, firstID, "confirmed", secondID, "participant-b"},
		{"participant-b", bob, secondID, "sold_out", firstID, "participant-a"},
	} {
		t.Run(p.name+" can only read their own receipt", func(t *testing.T) {
			list := get(t, "/v1/requests", p.token, p.otherParticipant, http.StatusOK)
			var receipts []struct{ ID, State string }
			if err := json.Unmarshal([]byte(list), &receipts); err != nil {
				t.Fatal(err)
			}
			if len(receipts) != 1 || receipts[0].ID != p.id || receipts[0].State != p.state {
				t.Fatalf("unexpected scoped receipt list: %s", list)
			}
			detail := get(t, "/v1/requests/"+p.id, p.token, p.otherParticipant, http.StatusOK)
			var own struct{ ID, State string }
			if err := json.Unmarshal([]byte(detail), &own); err != nil || own != receipts[0] {
				t.Fatalf("own receipt differs from listing: %s", detail)
			}
			foreign := get(t, "/v1/requests/"+p.otherID, p.token, p.otherParticipant, http.StatusNotFound)
			missing := get(t, "/v1/requests/00000000-0000-4000-8000-000000000000", p.token, "", http.StatusNotFound)
			if foreign != missing {
				t.Fatalf("foreign and missing receipts produce distinct responses: %q and %q", foreign, missing)
			}
		})
	}

	for _, c := range []struct{ name, cookie string }{
		{"anonymous", ""},
		{"expired", expired},
		{"malformed", "invalid-token"},
		{"unknown", base64.RawURLEncoding.EncodeToString(make([]byte, 32))},
	} {
		t.Run(c.name+" session cannot read participant data", func(t *testing.T) {
			for _, path := range []string{"/v1/sessions", "/v1/requests", "/v1/requests/" + firstID} {
				body := get(t, path, c.cookie, "participant-a", http.StatusUnauthorized)
				var response struct{ Error string }
				if err := json.Unmarshal([]byte(body), &response); err != nil || response.Error != "authentication required" {
					t.Fatalf("unexpected authentication response: %s", body)
				}
			}
		})
	}
}
