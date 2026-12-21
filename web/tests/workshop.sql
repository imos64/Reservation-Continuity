\set ON_ERROR_STOP on

-- Give the two-person race its own seat, independent of the recovery case.
INSERT INTO sessions (id, title, starts_at, capacity, remaining)
VALUES ('workshop-43', 'Glazing techniques', '2030-06-22 16:00:00+00', 1, 1);
