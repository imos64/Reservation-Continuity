package participantapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"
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
	if _, ok := s.db.Driver().(*pq.Driver); !ok {
		return Receipt{}, errors.New("booking admission requires lib/pq commit notices")
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return Receipt{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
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
	if commitErr := commitAdmission(ctx, conn, tx); commitErr != nil {
		return Receipt{}, commitErr
	}
	return receipt, err
}

func commitAdmission(ctx context.Context, conn *sql.Conn, tx *sql.Tx) error {
	// PostgreSQL can send a warning and a successful COMMIT tag when a timeout
	// or administrator cancels the replication wait after the local commit.
	// Ensure the driver receives warnings even if this role normally hides them.
	const enableWarnings = `SELECT set_config('client_min_messages', 'warning', true)
		WHERE current_setting('client_min_messages') = 'error'`
	if _, err := tx.ExecContext(ctx, enableWarnings); err != nil {
		return err
	}
	var previous func(*pq.Error)
	var warning *pq.Error
	err := conn.Raw(func(raw any) error {
		c := raw.(driver.Conn)
		previous = pq.NoticeHandler(c)
		pq.SetNoticeHandler(c, func(notice *pq.Error) {
			if strings.HasPrefix(notice.SQLState(), "01") || notice.SQLState() == "57P01" {
				warning = notice
			}
			if previous != nil {
				previous(notice)
			}
		})
		return nil
	})
	if err != nil {
		return err
	}
	// Raw only fails before invoking this callback if the connection is already
	// closed. Otherwise restore the original handler before releasing it to the pool.
	defer conn.Raw(func(raw any) error {
		pq.SetNoticeHandler(raw.(driver.Conn), previous)
		return nil
	})
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if warning != nil {
		return fmt.Errorf("booking commit durability unconfirmed: %w", warning)
	}
	return nil
}

func acknowledgeAdmission(ctx context.Context, tx *sql.Tx, participantID, key, sessionID string) (Receipt, error) {
	// After a canceled replication wait, a binding can be visible on the writer
	// without a confirmed standby flush. Generate WAL even for a terminal receipt
	// so this transaction obtains its own durability acknowledgment.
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
