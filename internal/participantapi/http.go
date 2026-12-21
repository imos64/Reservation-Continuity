package participantapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// ErrNotFound covers unknown sessions and receipts the caller cannot see.
var ErrNotFound = errors.New("not found")

// ErrBookingConflict means the participant reused a key or has already requested this workshop.
var ErrBookingConflict = errors.New("booking conflict")

type Session struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	StartsAt  time.Time `json:"starts_at"`
	Capacity  int       `json:"capacity"`
	Remaining int       `json:"remaining"`
}

type Receipt struct {
	ID         string     `json:"id"`
	SessionID  string     `json:"session_id"`
	State      string     `json:"state"`
	AcceptedAt time.Time  `json:"accepted_at"`
	DecidedAt  *time.Time `json:"decided_at"`
}

type Store interface {
	ResolveParticipant(ctx context.Context, tokenHash [32]byte) (string, error)
	ListSessions(ctx context.Context) ([]Session, error)
	ListReceipts(ctx context.Context, participantID string) ([]Receipt, error)
	GetReceipt(ctx context.Context, participantID, receiptID string) (Receipt, error)
	Admit(ctx context.Context, participantID, key, sessionID string) (Receipt, error)
}

// NewHandler serves the participant-facing reservation API.
func NewHandler(store Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		if path != "/v1/sessions" && path != "/v1/requests" && !strings.HasPrefix(path, "/v1/requests/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		booking := r.Method == http.MethodPost && path == "/v1/requests"
		if !booking && r.Method != http.MethodGet && r.Method != http.MethodHead {
			allowed := "GET, HEAD"
			if path == "/v1/requests" {
				allowed += ", POST"
			}
			w.Header().Set("Allow", allowed)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		participantID, err := authenticatedParticipant(ctx, r, store)
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if err != nil {
			unavailable(w)
			return
		}

		// Scope browser retries to the verified participant across sessions.
		// The scope is a storage namespace, never a credential. A tab left
		// open during an account change must not book for the new participant.
		digest := sha256.Sum256([]byte("reservation-web:v1:" + participantID))
		scope := base64.RawURLEncoding.EncodeToString(digest[:])
		if expected := r.Header.Get("If-Reservation-Scope"); expected != "" && expected != scope {
			writeError(w, http.StatusPreconditionFailed, "participant changed")
			return
		}
		w.Header().Set("Reservation-Scope", scope)

		if booking {
			admitBooking(ctx, w, r, store, participantID)
			return
		}
		switch path {
		case "/v1/sessions":
			sessions, err := store.ListSessions(ctx)
			if err != nil {
				unavailable(w)
				return
			}
			if sessions == nil {
				sessions = []Session{}
			}
			writeJSON(w, http.StatusOK, sessions)
		case "/v1/requests":
			receipts, err := store.ListReceipts(ctx, participantID)
			if err != nil {
				unavailable(w)
				return
			}
			if receipts == nil {
				receipts = []Receipt{}
			}
			writeJSON(w, http.StatusOK, receipts)
		default:
			id := strings.TrimPrefix(path, "/v1/requests/")
			if !validReceiptID(id) {
				writeError(w, http.StatusNotFound, "receipt not found")
				return
			}
			receipt, err := store.GetReceipt(ctx, participantID, id)
			switch {
			case errors.Is(err, ErrNotFound):
				writeError(w, http.StatusNotFound, "receipt not found")
			case err != nil:
				unavailable(w)
			default:
				writeJSON(w, http.StatusOK, receipt)
			}
		}
	})
}

func validReceiptID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

func unavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeError(w, http.StatusServiceUnavailable, "service temporarily unavailable")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		status = http.StatusInternalServerError
		b = []byte(`{"error":"unable to encode response"}`)
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
