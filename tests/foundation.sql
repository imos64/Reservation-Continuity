-- Run on a local test cluster as a role with CREATEDB:
-- psql -X -d postgres -f tests/foundation.sql
\set ON_ERROR_STOP on

SELECT current_database() AS control_db,
       'rc_foundation_' || replace(gen_random_uuid()::text, '-', '') AS test_db
\gset
\echo Testing in disposable database :test_db
CREATE DATABASE :"test_db" TEMPLATE template0;
\connect :test_db

\ir ../db/setup.sql

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM sessions WHERE id = 'workshop-42' AND capacity = 1 AND remaining = 1)
       OR (SELECT count(*) FROM participants WHERE id IN ('participant-a', 'participant-b')) <> 2 THEN
        RAISE EXCEPTION 'Expected a one-seat workshop and two synthetic participants';
    END IF;
END;
$$;

-- Keep one confirmed receipt and one pending job across the second setup.
BEGIN;
INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash, state, decided_at)
VALUES ('workshop-42', 'participant-a', 'key-a', 'hash-a', 'confirmed', now());
UPDATE sessions SET remaining = remaining - 1 WHERE id = 'workshop-42';
INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash)
VALUES ('workshop-42', 'participant-b', 'key-b', 'hash-b');
INSERT INTO allocation_jobs (request_id)
SELECT id FROM requests WHERE participant_id = 'participant-b';
INSERT INTO request_events (request_id, event_type, actor)
SELECT id, 'admitted', 'participant-b' FROM requests WHERE participant_id = 'participant-b';
INSERT INTO participant_sessions (token_digest, participant_id, expires_at)
VALUES (decode(repeat('ab', 32), 'hex'), 'participant-b', '2030-06-16 00:00:00+00');
CREATE TEMP TABLE original_receipts AS SELECT id, state FROM requests;
COMMIT;

\ir ../db/setup.sql

DO $$
BEGIN
    IF (SELECT count(*) FROM schema_migrations WHERE version IN (1, 2)) <> 2
       OR NOT EXISTS (SELECT FROM sessions WHERE id = 'workshop-42' AND remaining = 0)
       OR (SELECT count(*) FROM requests) <> 2
       OR EXISTS (SELECT id, state FROM original_receipts EXCEPT SELECT id, state FROM requests)
       OR (SELECT count(*) FROM allocation_jobs) <> 1
       OR (SELECT count(*) FROM request_events) <> 1 THEN
        RAISE EXCEPTION 'Second setup changed the migration, inventory, receipts, jobs, or history';
    END IF;
    IF NOT EXISTS (SELECT FROM participant_sessions WHERE token_digest = decode(repeat('ab', 32), 'hex')
                   AND participant_id = 'participant-b' AND expires_at = '2030-06-16 00:00:00+00') THEN
        RAISE EXCEPTION 'Second setup changed the participant session';
    END IF;

    -- Vary only one half of the uniqueness contract in each negative case.
    INSERT INTO sessions (id, title, starts_at, capacity, remaining)
    VALUES ('workshop-secondary', 'Second workshop', now(), 1, 1);
    BEGIN
        INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash)
        VALUES ('workshop-secondary', 'participant-b', 'key-b', 'hash-b');
        RAISE EXCEPTION 'An existing key was accepted for a different workshop';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash)
        VALUES ('workshop-42', 'participant-b', 'different-key', 'hash-b');
        RAISE EXCEPTION 'A second key booked the same workshop for the same participant';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
    BEGIN
        UPDATE sessions SET remaining = -1 WHERE id = 'workshop-42';
        RAISE EXCEPTION 'Negative remaining inventory was accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        UPDATE sessions SET remaining = capacity + 1 WHERE id = 'workshop-42';
        RAISE EXCEPTION 'Remaining inventory above capacity was accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        UPDATE requests SET state = 'sold_out' WHERE participant_id = 'participant-a';
        RAISE EXCEPTION 'A terminal decision was changed';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    UPDATE requests SET acknowledgement_count = acknowledgement_count + 1
    WHERE participant_id = 'participant-a';
    IF NOT EXISTS (SELECT FROM requests WHERE participant_id = 'participant-a'
                                         AND state = 'confirmed' AND acknowledgement_count = 1) THEN
        RAISE EXCEPTION 'Updating acknowledgment metadata changed the decision or did not persist';
    END IF;
    -- The same key is valid for another participant making a distinct request.
    INSERT INTO requests (session_id, participant_id, idempotency_key, payload_hash)
    VALUES ('workshop-secondary', 'participant-a', 'key-b', 'hash-secondary');
END;
$$;

\connect :control_db
DROP DATABASE :"test_db";
\echo Foundation smoke test passed.
