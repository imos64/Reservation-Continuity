package participantapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
)

const sessionCookieName = "rc_session"

func authenticatedParticipant(ctx context.Context, r *http.Request, store Store) (string, error) {
	var token string
	for _, cookie := range r.Cookies() {
		if cookie.Name != sessionCookieName {
			continue
		}
		if token != "" || len(cookie.Value) != base64.RawURLEncoding.EncodedLen(32) {
			return "", ErrNotFound
		}
		token = cookie.Value
	}
	if token == "" {
		return "", ErrNotFound
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil {
		return "", ErrNotFound
	}
	return store.ResolveParticipant(ctx, sha256.Sum256(raw))
}
