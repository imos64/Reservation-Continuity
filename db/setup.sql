\set ON_ERROR_STOP on

BEGIN ISOLATION LEVEL READ COMMITTED;
SET LOCAL search_path = public;

-- Concurrent setup processes must agree on which migrations still need to run.
SELECT pg_advisory_xact_lock(hashtextextended('reservation-continuity/db/setup', 0));

CREATE TABLE IF NOT EXISTS schema_migrations (
    version integer PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);

SELECT NOT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 1) AS apply_initial
\gset
\if :apply_initial
    \ir migrations/001_initial.sql
    INSERT INTO schema_migrations (version) VALUES (1);
\endif

SELECT NOT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 2) AS apply_participant_sessions
\gset
\if :apply_participant_sessions
    \ir migrations/002_participant_sessions.sql
    INSERT INTO schema_migrations (version) VALUES (2);
\endif

\ir fixtures/workshop.sql
COMMIT;
