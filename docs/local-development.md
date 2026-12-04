# Local PostgreSQL setup

Start from the repository root with PostgreSQL 13 or newer and its client utilities installed. The examples below use a local development database owned by your operating-system user. The schema and fixtures run directly through `psql` and do not require Kubernetes.

## Use an existing local development server

Create a new, disposable database once, then apply the schema and workshop fixtures. Use a development role that can create tables in that database.

```sh
createdb reservation_continuity_dev
psql -X --dbname=reservation_continuity_dev --file=db/setup.sql
```

## Start an isolated server on Linux or macOS

If there is no local server, run the following as a regular user in a POSIX shell. The server accepts connections through a private Unix socket in the temporary directory. Keep the same shell open for the checks below.

```sh
rc_pg_dir="$(mktemp -d)"
export PGHOST="$rc_pg_dir"
export PGPORT=55432
initdb -D "$rc_pg_dir/data" --auth-local=trust --auth-host=reject
pg_ctl -D "$rc_pg_dir/data" -l "$rc_pg_dir/server.log" \
  -o "-k '$PGHOST' -p $PGPORT -c listen_addresses=''" -w start
createdb reservation_continuity_dev
psql -X --dbname=reservation_continuity_dev --file=db/setup.sql
```

## Verify the workshop

A fresh setup creates workshop `workshop-42` with one seat and two synthetic participants, `participant-a` and `participant-b`. These identifiers are fixtures for the API and worker tests. Reapplying setup should preserve existing reservations and the current seat count.

```sh
psql -X --dbname=reservation_continuity_dev -c "SELECT id, capacity, remaining FROM sessions WHERE id = 'workshop-42'"
psql -X --dbname=reservation_continuity_dev -c "SELECT id FROM participants ORDER BY id"
```

## Run the database smoke test

On a local test server, connect to the maintenance database with a development role that can create databases. The test creates a separate disposable database to check migration replay, inventory preservation, and the reservation constraints.

```sh
psql -X --dbname=postgres --file=tests/foundation.sql
```

To stop the isolated server started above, use the same shell.

```sh
pg_ctl -D "$rc_pg_dir/data" -m fast -w stop
```
