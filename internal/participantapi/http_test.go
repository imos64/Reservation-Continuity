package participantapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const exampleReceiptID = "74c57ab4-5c14-4d1a-a836-2048cb431bd7"

type fakeStore struct {
	participant    string
	authErr        error
	readErr        error
	sessions       []Session
	receipts       []Receipt
	lookup         Receipt
	digests        [][32]byte
	readOwners     []string
	readReceiptIDs []string
	admission      Receipt
	admitErr       error
	admitCalls     []admissionCall
}

func (s *fakeStore) ResolveParticipant(_ context.Context, digest [32]byte) (string, error) {
	s.digests = append(s.digests, digest)
	return s.participant, s.authErr
}

func (s *fakeStore) ListSessions(context.Context) ([]Session, error) {
	return s.sessions, s.readErr
}

func (s *fakeStore) ListReceipts(_ context.Context, owner string) ([]Receipt, error) {
	s.readOwners = append(s.readOwners, owner)
	return s.receipts, s.readErr
}

func (s *fakeStore) GetReceipt(_ context.Context, owner, id string) (Receipt, error) {
	s.readOwners = append(s.readOwners, owner)
	s.readReceiptIDs = append(s.readReceiptIDs, id)
	return s.lookup, s.readErr
}

func validTestToken() string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xAB}, 32))
}

func readWithCookies(t *testing.T, store *fakeStore, target string, cookies ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Participant-ID", "untrusted")
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: c})
	}
	out := httptest.NewRecorder()
	NewHandler(store).ServeHTTP(out, req)
	if out.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("shared caching must be disabled for %s", target)
	}
	if out.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected content type %q", out.Header().Get("Content-Type"))
	}
	return out
}

func TestReadEndpointsUseOnlyVerifiedSessions(t *testing.T) {
	raw := bytes.Repeat([]byte{0xAB}, 32)
	token := validTestToken()
	for _, path := range []string{"/v1/sessions", "/v1/requests", "/v1/requests/" + exampleReceiptID} {
		t.Run(path, func(t *testing.T) {
			for _, cookies := range [][]string{nil, {""}, {"short"}, {strings.Repeat("!", 43)}, {strings.Repeat("A", 42) + "B"}, {token, token}} {
				s := &fakeStore{}
				got := readWithCookies(t, s, path+"?participant_id=untrusted", cookies...)
				if got.Code != http.StatusUnauthorized || len(s.digests) != 0 {
					t.Errorf("invalid credential on %s returned %d with %d database lookups", path, got.Code, len(s.digests))
				}
			}
			s := &fakeStore{authErr: ErrNotFound}
			got := readWithCookies(t, s, path, token)
			if got.Code != http.StatusUnauthorized || len(s.digests) != 1 || s.digests[0] != sha256.Sum256(raw) {
				t.Fatalf("unrecognized or expired session returned %d, digest lookups %v", got.Code, s.digests)
			}
		})
	}
}

func TestReceiptReadsUseTheVerifiedOwnerAndPublicFields(t *testing.T) {
	when := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	row := Receipt{ID: exampleReceiptID, SessionID: "workshop-42", State: "pending", AcceptedAt: when}
	s := &fakeStore{participant: "verified", lookup: row, receipts: []Receipt{row}}
	token := validTestToken()
	list := readWithCookies(t, s, "/v1/requests?participant_id=untrusted", token)
	detail := readWithCookies(t, s, "/v1/requests/"+exampleReceiptID+"?participant_id=untrusted", token)
	if list.Code != http.StatusOK || detail.Code != http.StatusOK {
		t.Fatalf("list returned %d, detail returned %d", list.Code, detail.Code)
	}
	if len(s.readOwners) != 2 || s.readOwners[0] != "verified" || s.readOwners[1] != "verified" ||
		len(s.readReceiptIDs) != 1 || s.readReceiptIDs[0] != exampleReceiptID {
		t.Fatalf("owners and receipt IDs passed to store: %v %v", s.readOwners, s.readReceiptIDs)
	}
	var rows []map[string]any
	if err := json.Unmarshal(list.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("unexpected receipt list %s", list.Body.String())
	}
	var one map[string]any
	if err := json.Unmarshal(detail.Body.Bytes(), &one); err != nil {
		t.Fatal(err)
	}
	for _, fields := range []map[string]any{rows[0], one} {
		decision, hasDecision := fields["decided_at"]
		if len(fields) != 5 || fields["id"] != exampleReceiptID || fields["session_id"] != "workshop-42" ||
			fields["state"] != "pending" || fields["accepted_at"] != "2026-12-03T18:00:00Z" || !hasDecision || decision != nil {
			t.Errorf("unexpected public receipt fields: %v", fields)
		}
	}
}

func TestReceiptNotFoundResponsesMatch(t *testing.T) {
	s := &fakeStore{participant: "verified", readErr: ErrNotFound}
	for _, id := range []string{exampleReceiptID, "bogus", "", exampleReceiptID + "/other", "zzzzzzzz-0000-0000-0000-000000000000"} {
		got := readWithCookies(t, s, "/v1/requests/"+id, validTestToken())
		if got.Code != http.StatusNotFound || got.Body.String() != `{"error":"receipt not found"}` {
			t.Errorf("unexpected not-found response for %q: %d %s", id, got.Code, got.Body.String())
		}
	}
	if len(s.readReceiptIDs) != 1 || s.readReceiptIDs[0] != exampleReceiptID {
		t.Fatalf("only syntactically valid receipt IDs should reach the database: %v", s.readReceiptIDs)
	}
}

func TestEmptyListsAndDatabaseFailures(t *testing.T) {
	for _, path := range []string{"/v1/sessions", "/v1/requests"} {
		out := readWithCookies(t, &fakeStore{participant: "verified"}, path, validTestToken())
		if out.Code != http.StatusOK || out.Body.String() != "[]" {
			t.Errorf("empty %s returned %d %s", path, out.Code, out.Body)
		}
	}
	dbErr := errors.New("internal database detail")
	for _, path := range []string{"/v1/sessions", "/v1/requests", "/v1/requests/" + exampleReceiptID} {
		for _, s := range []*fakeStore{{authErr: dbErr}, {participant: "verified", readErr: dbErr}} {
			got := readWithCookies(t, s, path, validTestToken())
			if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") == "" ||
				got.Body.String() != `{"error":"service temporarily unavailable"}` {
				t.Errorf("unexpected failure response on %s: %d %s", path, got.Code, got.Body)
			}
		}
	}
}

func TestBrowserScopeFollowsTheVerifiedParticipant(t *testing.T) {
	store := &fakeStore{participant: "participant-a"}
	token := validTestToken()
	getScope := func() string {
		return readWithCookies(t, store, "/v1/sessions", token).Header().Get("Reservation-Scope")
	}
	a := getScope()
	if a == "" || a == token || a == store.participant || a != getScope() {
		t.Fatal("expected a stable browser namespace separate from the cookie and participant ID")
	}
	if scope := readWithCookies(t, store, "/v1/sessions").Header().Get("Reservation-Scope"); scope != "" {
		t.Fatal("anonymous request received a participant scope")
	}

	store.participant = "participant-b"
	if b := getScope(); b == "" || a == b {
		t.Fatal("participants must have separate browser namespaces")
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/requests", strings.NewReader(`{"session_id":"workshop-42"}`))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	req.Header.Set("If-Reservation-Scope", a)
	req.Header.Set("Idempotency-Key", "first-browser-key")
	out := httptest.NewRecorder()
	NewHandler(store).ServeHTTP(out, req)
	if out.Code != http.StatusPreconditionFailed || len(store.admitCalls) != 0 {
		t.Fatalf("stale tab reached admission: status=%d calls=%d", out.Code, len(store.admitCalls))
	}
}
