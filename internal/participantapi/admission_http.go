package participantapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxBookingBody = 8 * 1024

func admitBooking(ctx context.Context, w http.ResponseWriter, r *http.Request, store Store, participantID string) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !validBookingKey(keys[0]) {
		writeError(w, http.StatusBadRequest, "provide one valid Idempotency-Key")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBookingBody))
	sessionID, ok := bookingSessionID(body)
	if err != nil || !ok {
		writeError(w, http.StatusBadRequest, "provide a JSON object with one nonempty session_id")
		return
	}

	receipt, err := store.Admit(ctx, participantID, keys[0], sessionID)
	switch {
	case errors.Is(err, ErrBookingConflict):
		if receipt.ID != "" {
			w.Header().Set("Location", "/v1/requests/"+receipt.ID)
			writeError(w, http.StatusConflict, "this workshop already has a booking request")
		} else {
			writeError(w, http.StatusConflict, "this idempotency key was used for a different booking request")
		}
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "workshop not found")
	case err != nil:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, "booking outcome unavailable. Retry with the same Idempotency-Key")
	default:
		w.Header().Set("Location", "/v1/requests/"+receipt.ID)
		status := http.StatusOK
		if receipt.State == "pending" {
			status = http.StatusAccepted
		}
		writeJSON(w, status, receipt)
	}
}

func validBookingKey(key string) bool {
	if len(key) > 255 || strings.TrimSpace(key) == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < ' ' || key[i] > '~' {
			return false
		}
	}
	return true
}

func bookingSessionID(body []byte) (string, bool) {
	if !utf8.Valid(body) {
		return "", false
	}
	// Read the single field explicitly. Unmarshaling a struct would accept
	// repeated keys and case-insensitive alternatives for session_id.
	d := json.NewDecoder(bytes.NewReader(body))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return "", false
	}
	key, err := d.Token()
	if err != nil || key != "session_id" {
		return "", false
	}
	var id string
	if err := d.Decode(&id); err != nil || strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
		return "", false
	}
	// encoding/json substitutes U+FFFD for isolated UTF-16 surrogates.
	// Keep a literal replacement character distinct from malformed input.
	if strings.ContainsRune(id, utf8.RuneError) && !validSurrogatePairs(body) {
		return "", false
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return "", false
	}
	_, err = d.Token()
	return id, err == io.EOF
}

func validSurrogatePairs(body []byte) bool {
	var high rune
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			if high != 0 {
				return false
			}
			continue
		}
		i++ // Skip escaped backslashes and other single-character escapes.
		if i >= len(body) || body[i] != 'u' || i+4 >= len(body) {
			if high != 0 {
				return false
			}
			continue
		}
		unit, err := strconv.ParseUint(string(body[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		r := rune(unit)
		switch {
		case high != 0:
			if utf16.DecodeRune(high, r) == utf8.RuneError {
				return false
			}
			high = 0
		case r >= 0xD800 && r <= 0xDBFF:
			high = r
		case utf16.IsSurrogate(r):
			return false
		}
	}
	return high == 0
}
