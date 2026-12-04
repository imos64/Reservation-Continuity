CREATE TABLE participants (
    id text PRIMARY KEY
);

CREATE TABLE sessions (
    id text PRIMARY KEY,
    title text NOT NULL,
    starts_at timestamptz NOT NULL,
    capacity integer NOT NULL CHECK (capacity >= 0),
    remaining integer NOT NULL CHECK (remaining BETWEEN 0 AND capacity)
);

CREATE TABLE requests (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id text NOT NULL REFERENCES sessions (id),
    participant_id text NOT NULL REFERENCES participants (id),
    idempotency_key text NOT NULL CHECK (idempotency_key <> ''),
    payload_hash text NOT NULL CHECK (payload_hash <> ''),
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'confirmed', 'sold_out')),
    accepted_at timestamptz NOT NULL DEFAULT now(),
    decided_at timestamptz,
    acknowledgement_count bigint NOT NULL DEFAULT 0 CHECK (acknowledgement_count >= 0),
    UNIQUE (participant_id, idempotency_key),
    UNIQUE (participant_id, session_id),
    CHECK ((state = 'pending') = (decided_at IS NULL))
);

-- Replays may update acknowledgement_count even after a decision. The original
-- request and its terminal outcome must continue to identify the same booking.
CREATE FUNCTION guard_request_update() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.id, NEW.session_id, NEW.participant_id, NEW.idempotency_key, NEW.payload_hash, NEW.accepted_at)
       IS DISTINCT FROM
       ROW(OLD.id, OLD.session_id, OLD.participant_id, OLD.idempotency_key, OLD.payload_hash, OLD.accepted_at) THEN
        RAISE EXCEPTION 'the original reservation request cannot be changed' USING ERRCODE = '23514';
    END IF;
    IF OLD.state <> 'pending' AND
       ROW(NEW.state, NEW.decided_at) IS DISTINCT FROM ROW(OLD.state, OLD.decided_at) THEN
        RAISE EXCEPTION 'a terminal reservation decision cannot be changed' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER preserve_request
BEFORE UPDATE ON requests
FOR EACH ROW EXECUTE FUNCTION guard_request_update();

CREATE TABLE allocation_jobs (
    request_id uuid PRIMARY KEY REFERENCES requests (id),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    failure_count integer NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
    last_error_category text
);

CREATE INDEX allocation_jobs_due_idx ON allocation_jobs (next_attempt_at, request_id);

CREATE TABLE request_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request_id uuid NOT NULL REFERENCES requests (id),
    event_type text NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor text NOT NULL,
    diagnostic_category text
);

CREATE INDEX request_events_timeline_idx ON request_events (request_id, occurred_at, id);
