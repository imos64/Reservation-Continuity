# Local development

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

## Run the participant API

Use Go 1.22 or newer. Set `DATABASE_URL` to the disposable database you initialized above. For the isolated Unix-socket server, run this in the setup shell so it uses the same socket and port.

```sh
export DATABASE_URL="postgresql:///reservation_continuity_dev?host=$PGHOST&port=$PGPORT&sslmode=disable"
```

For a local TCP server, use its connection URL, for example `postgresql://127.0.0.1:5432/reservation_continuity_dev?sslmode=disable`.

Issue a session for a synthetic participant before starting the API. The trusted operator command writes the complete cookie value (`rc_session=...`) to standard output. The session expires after one hour. Run the command only against an isolated development database with synthetic participants. There is no public login or session issuance endpoint.

```sh
rc_cookie="$(go run ./cmd/participant-session -participant participant-a)"
```

In a second shell at the repository root, set `DATABASE_URL` to the same value and start the server. `RC_HTTP_ADDR` optionally overrides the default listener `127.0.0.1:8080`.

```sh
go run ./cmd/reservation-api
```

In the first shell, pass the session cookie to each read. The fixture returns `workshop-42` with one remaining seat on a fresh database and an empty receipt list. The example receipt ID is absent and returns `404`. Looking up a receipt owned by another participant returns the same response.

```sh
api=http://127.0.0.1:8080/v1
curl --cookie "$rc_cookie" "$api/sessions"
curl --cookie "$rc_cookie" "$api/requests"
curl -i --cookie "$rc_cookie" "$api/requests/00000000-0000-0000-0000-000000000000"
```

## Test the participant API

Run `go test ./...` for the unit tests. The PostgreSQL integration test uses a disposable server listening on `localhost` or a loopback IP address over TCP. Put `psql` on `PATH` and set `RC_TEST_DATABASE_URL` to the maintenance database on that server. Its role needs `CREATEDB` so the test can create and remove a fresh database. Adjust the port and role for your local server.

```sh
export RC_TEST_DATABASE_URL='postgresql://127.0.0.1:5432/postgres?sslmode=disable'
go test -tags=integration -count=1 -v ./tests -run '^TestParticipantAPI$'
```

The receipt privacy checks use two synthetic participants. They verify that the owner can list and fetch a receipt, the other participant cannot see it in their list, and fetching its ID returns the same `404` as an unknown ID. The API determines ownership from the verified session cookie and ignores caller-supplied identity headers.

## Run the database smoke test

On a local test server, connect to the maintenance database with a development role that can create databases. The test creates a separate disposable database to check migration replay, inventory preservation, and the reservation constraints.

```sh
psql -X --dbname=postgres --file=tests/foundation.sql
```

To stop the isolated server started above, use the same shell.

```sh
pg_ctl -D "$rc_pg_dir/data" -m fast -w stop
```
