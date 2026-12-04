package participantapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type admissionCall struct {
	owner, key, sessionID string
}

func (s *fakeStore) Admit(_ context.Context, owner, key, sessionID string) (Receipt, error) {
	s.admitCalls = append(s.admitCalls, admissionCall{owner, key, sessionID})
	return s.admission, s.admitErr
}

func submit(t *testing.T, s *fakeStore, body string, authenticated bool, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/requests?participant_id=untrusted", strings.NewReader(body))
	r.Header.Set("X-Participant-ID", "untrusted")
	for _, key := range keys {
		r.Header.Add("Idempotency-Key", key)
	}
	if authenticated {
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: validTestToken()})
	}
	w := httptest.NewRecorder()
	NewHandler(s).ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected booking response headers: %v", w.Header())
	}
	return w
}

func TestBookingSubmissionUsesAuthenticatedIdentityAndDecodedIntent(t *testing.T) {
	const key = "client key, version=2!"
	s := &fakeStore{participant: "verified", admission: Receipt{ID: exampleReceiptID, SessionID: "workshop-42", State: "pending"}}
	for _, body := range []string{`{"session_id":"workshop-42"}`, " {\n \"session_\\u0069d\" : \"workshop-\\u0034\\u0032\" }\n"} {
		got := submit(t, s, body, true, key)
		var receipt Receipt
		if got.Code != http.StatusAccepted || got.Header().Get("Location") != "/v1/requests/"+exampleReceiptID ||
			json.Unmarshal(got.Body.Bytes(), &receipt) != nil || receipt != s.admission {
			t.Fatalf("unexpected admission response: %d %v %s", got.Code, got.Header(), got.Body)
		}
	}
	want := admissionCall{owner: "verified", key: key, sessionID: "workshop-42"}
	if len(s.admitCalls) != 2 || s.admitCalls[0] != want || s.admitCalls[1] != want {
		t.Fatalf("parsed admissions: %v", s.admitCalls)
	}
}

func TestBookingRejectsMalformedInputBeforeAdmission(t *testing.T) {
	const goodBody = `{"session_id":"workshop-42"}`
	for _, keys := range [][]string{nil, {""}, {"   "}, {"one", "two"}, {"one", "one"}, {"a\tb"}, {"\u007f"}, {"non-ascii-�"}, {strings.Repeat("x", 256)}} {
		s := &fakeStore{participant: "verified"}
		got := submit(t, s, goodBody, true, keys...)
		if got.Code != http.StatusBadRequest || len(s.admitCalls) != 0 {
			t.Errorf("header %q returned %d and %d admissions", keys, got.Code, len(s.admitCalls))
		}
	}
	for _, body := range []string{
		"", "null", "[]", "{}", `{"session_id":null}`, `{"session_id":42}`, `{"session_id":"   "}`,
		`{"Session_ID":"workshop-42"}`, `{"session_id":"a","session_id":"b"}`, `{"session_id":"a","participant_id":"b"}`,
		`{"participant_id":"b","session_id":"a"}`, goodBody + " {}", goodBody + " garbage",
		`{"session_id":"nul\u0000"}`, "{\"session_id\":\"\xff\"}", goodBody + strings.Repeat(" ", maxBookingBody),
		`{"session_id":"\ud800"}`, `{"session_id":"\udc00"}`, `{"session_id":"\ud800x\udc00"}`,
	} {
		s := &fakeStore{participant: "verified"}
		got := submit(t, s, body, true, "test-key")
		if got.Code != http.StatusBadRequest || len(s.admitCalls) != 0 {
			t.Errorf("body %.65q returned %d and %d admissions", body, got.Code, len(s.admitCalls))
		}
	}
	s := &fakeStore{}
	got := submit(t, s, "not JSON", false)
	if got.Code != http.StatusUnauthorized || len(s.admitCalls) != 0 {
		t.Fatalf("missing credentials must take precedence over malformed input: %d", got.Code)
	}
}

func TestBookingAcceptsUnicodeWorkshopIDs(t *testing.T) {
	for _, trial := range []struct{ body, id string }{
		{`{"session_id":"literal-?"}`, "literal-?"},
		{`{"session_id":"escaped-\uFFFD"}`, "escaped-?"},
		{`{"session_id":"pair-\uD83D\uDE80-?"}`, "pair-??-?"},
		{`{"session_id":"text-\\ud800-?"}`, `text-\ud800-?`},
	} {
		id, ok := bookingSessionID([]byte(trial.body))
		if !ok || id != trial.id {
			t.Errorf("parsed %s as %q, valid=%v", trial.body, id, ok)
		}
	}
}

func TestBookingMapsStoredOutcomesAndUncertainCommit(t *testing.T) {
	tests := []struct {
		name         string
		receipt      Receipt
		err          error
		status       int
		wantLocation bool
	}{
		{"confirmed replay", Receipt{ID: exampleReceiptID, State: "confirmed"}, nil, 200, true},
		{"sold out replay", Receipt{ID: exampleReceiptID, State: "sold_out"}, nil, 200, true},
		{"second key for workshop", Receipt{ID: exampleReceiptID}, ErrBookingConflict, 409, true},
		{"changed intent", Receipt{}, fmt.Errorf("admission: %w", ErrBookingConflict), 409, false},
		{"unknown workshop", Receipt{}, ErrNotFound, 404, false},
		{"uncertain commit", Receipt{}, errors.New("internal connection failure"), 503, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &fakeStore{participant: "verified", admission: tt.receipt, admitErr: tt.err}
			got := submit(t, s, `{"session_id":"workshop-42"}`, true, "test-key")
			var wantLocation string
			if tt.wantLocation {
				wantLocation = "/v1/requests/" + exampleReceiptID
			}
			if got.Code != tt.status || got.Header().Get("Location") != wantLocation {
				t.Fatalf("got %d, Location %q, body %s", got.Code, got.Header().Get("Location"), got.Body)
			}
			if tt.status == 503 && (got.Header().Get("Retry-After") == "" || !strings.Contains(got.Body.String(), "same Idempotency-Key")) {
				t.Errorf("missing same-key retry instructions: %v %s", got.Header(), got.Body)
			}
		})
	}
}
