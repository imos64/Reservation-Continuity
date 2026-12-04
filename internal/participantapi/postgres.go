package participantapi

import (
	"context"
	"database/sql"
	"errors"
)

type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) ResolveParticipant(ctx context.Context, tokenHash [32]byte) (string, error) {
	const query = `SELECT participant_id FROM public.participant_sessions
		WHERE token_digest = $1 AND expires_at > statement_timestamp()`
	var participantID string
	err := s.db.QueryRowContext(ctx, query, tokenHash[:]).Scan(&participantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return participantID, err
}

func (s *PostgresStore) ListSessions(ctx context.Context) ([]Session, error) {
	const query = `SELECT id, title, starts_at, capacity, remaining FROM public.sessions
		ORDER BY starts_at, id`
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sessions := make([]Session, 0)
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.ID, &session.Title, &session.StartsAt, &session.Capacity, &session.Remaining); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

const ownedReceipts = `SELECT id, session_id, state, accepted_at, decided_at
	FROM public.requests WHERE participant_id = $1`

func (s *PostgresStore) ListReceipts(ctx context.Context, participantID string) ([]Receipt, error) {
	rows, err := s.db.QueryContext(ctx, ownedReceipts+` ORDER BY accepted_at DESC, id`, participantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	receipts := make([]Receipt, 0)
	for rows.Next() {
		receipt, err := scanReceipt(rows)
		if err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}

func (s *PostgresStore) GetReceipt(ctx context.Context, participantID, receiptID string) (Receipt, error) {
	row := s.db.QueryRowContext(ctx, ownedReceipts+` AND id = $2`, participantID, receiptID)
	receipt, err := scanReceipt(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	return receipt, err
}

func scanReceipt(row interface{ Scan(...any) error }) (Receipt, error) {
	var receipt Receipt
	err := row.Scan(&receipt.ID, &receipt.SessionID, &receipt.State, &receipt.AcceptedAt, &receipt.DecidedAt)
	return receipt, err
}
