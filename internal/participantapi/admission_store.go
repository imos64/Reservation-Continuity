package participantapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
)

const insertAdmission = `
	WITH admitted AS (
		INSERT INTO public.requests (participant_id, idempotency_key, session_id, payload_hash)
		SELECT $1, $2, id, $4 FROM public.sessions WHERE id = $3
		ON CONFLICT DO NOTHING
		RETURNING id, session_id, state, accepted_at, decided_at
	), queued AS (
		INSERT INTO public.allocation_jobs (request_id)
		SELECT id FROM admitted
	), logged AS (
		INSERT INTO public.request_events (request_id, event_type, actor)
		SELECT id, 'admitted', $1 FROM admitted
	)
	SELECT id, session_id, state, accepted_at, decided_at FROM admitted`

// Admit persists a booking or recovers its existing receipt on the database writer.
func (s *PostgresStore) Admit(ctx context.Context, participantID, key, sessionID string) (Receipt, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
		return Receipt{}, err
	}

	// The parsed session ID is the entire v1 payload. JSON escaping and spacing
	// therefore do not change the fingerprint stored with the original receipt.
	digest := sha256.Sum256([]byte(sessionID))
	receipt, err := scanReceipt(tx.QueryRowContext(ctx, insertAdmission,
		participantID, key, sessionID, hex.EncodeToString(digest[:])))
	if errors.Is(err, sql.ErrNoRows) {
		// A concurrent insert that won the unique constraint may have committed
		// after the insert's snapshot. Read Committed gives this lookup a new one.
		receipt, err = acknowledgeAdmission(ctx, tx, participantID, key, sessionID)
	}
	if err != nil && !errors.Is(err, ErrBookingConflict) {
		return Receipt{}, err
	}
	if commitErr := tx.Commit(); commitErr != nil {
		return Receipt{}, commitErr
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Receipt{}, ctxErr
	}
	return receipt, err
}

func acknowledgeAdmission(ctx context.Context, tx *sql.Tx, participantID, key, sessionID string) (Receipt, error) {
	// A binding can be visible locally while its original commit is waiting on
	// replication. Generate WAL even for an already terminal receipt, so this
	// transaction obtains its own durability acknowledgment before returning it.
	const query = `
		WITH original AS (
			SELECT id FROM public.requests
			WHERE participant_id = $1 AND (idempotency_key = $2 OR session_id = $3)
			ORDER BY (idempotency_key = $2) DESC
			LIMIT 1
		)
		UPDATE public.requests AS r SET acknowledgement_count = r.acknowledgement_count + 1
		FROM original WHERE r.id = original.id
		RETURNING r.id, r.session_id, r.state, r.accepted_at, r.decided_at, r.idempotency_key`
	var receipt Receipt
	var originalKey string
	err := tx.QueryRowContext(ctx, query, participantID, key, sessionID).Scan(
		&receipt.ID, &receipt.SessionID, &receipt.State, &receipt.AcceptedAt, &receipt.DecidedAt, &originalKey)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM public.sessions WHERE id = $1)`, sessionID).Scan(&exists)
		if err != nil {
			return Receipt{}, err
		}
		if exists {
			return Receipt{}, errors.New("could not resolve reservation after insert conflict")
		}
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, err
	}
	if originalKey != key {
		return receipt, ErrBookingConflict
	}
	// Compare the actual v1 intent. This also recovers receipts created with
	// older fixture hashes without changing their immutable request metadata.
	if receipt.SessionID != sessionID {
		return Receipt{}, ErrBookingConflict
	}
	return receipt, nil
}
