-- Two synthetic participants can contend for the single seat. Re-running setup
-- must leave the current inventory and all request history intact.
INSERT INTO participants (id)
VALUES ('participant-a'), ('participant-b')
ON CONFLICT (id) DO NOTHING;

INSERT INTO sessions (id, title, starts_at, capacity, remaining)
VALUES ('workshop-42', 'Introduction to pottery', '2030-06-15 14:00:00+00', 1, 1)
ON CONFLICT (id) DO NOTHING;
