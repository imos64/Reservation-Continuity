CREATE TABLE participant_sessions (
    token_digest bytea PRIMARY KEY CHECK (octet_length(token_digest) = 32),
    participant_id text NOT NULL REFERENCES participants (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
