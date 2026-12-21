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

## Submit a booking and recover its receipt

Use the same shell and `rc_session` cookie. Keep one request key for this participant's booking attempt. The example sends the same workshop and key twice so you can compare the receipts.

```sh
key=local-pottery-booking-1
workshop='{"session_id":"workshop-42"}'

submit_booking() {
  curl -sS -i --cookie "$rc_cookie" \
    -H 'Content-Type: application/json' -H "Idempotency-Key: $1" \
    --data "$2" "$api/requests"
}

submit_booking "$key" "$workshop"
submit_booking "$key" "$workshop"
curl -sS --cookie "$rc_cookie" "$api/requests"
```

With the worker stopped and a fresh database, the first call returns `202 Accepted`, a receipt with `state` set to `pending`, and a `Location` header of the form `/v1/requests/{id}`. If that response is lost, the second call recovers the same receipt ID and location. The receipt list contains one booking. Admission leaves the seat available until allocation. A replay returns `202` while pending and `200` once the receipt is `confirmed` or `sold_out`.

With the original booking in place, these examples exercise the conflict and missing-workshop responses.

```sh
submit_booking "$key" '{"session_id":"another-workshop"}'       # 409, same key with changed intent
submit_booking local-pottery-booking-2 "$workshop"             # 409, existing receipt location
submit_booking local-missing-1 '{"session_id":"no-such-id"}'  # 404, new key for an unknown workshop
```

## Run the allocation worker

Keep the API running. In the booking shell, use the same `DATABASE_URL` and process the pending workshop booking.

```sh
go run ./cmd/allocation-worker -once
submit_booking "$key" "$workshop"
curl -sS --cookie "$rc_cookie" "$api/sessions"
```

On the one-seat fixture, the replay returns `200 OK` with the original receipt ID and `state` set to `confirmed`. The workshop now has zero seats remaining. Book as the second synthetic participant to see the sold-out outcome.

```sh
rc_cookie="$(go run ./cmd/participant-session -participant participant-b)"
submit_booking second-pottery-booking "$workshop"
go run ./cmd/allocation-worker -once
submit_booking second-pottery-booking "$workshop"
```

The second participant keeps their own receipt ID. Its state changes from `pending` to `sold_out`, and the seat count stays at zero. Each decision adds one history entry and removes that receipt’s pending job in the same commit.

For continuous processing, run `go run ./cmd/allocation-worker` in another shell with the same `DATABASE_URL`. It processes due bookings until interrupted and waits one second between polls when the queue is empty.

## Test the participant API

Run `go test ./...` for the unit tests. The PostgreSQL integration test uses a disposable server listening on `localhost` or a loopback IP address over TCP. Put `psql` on `PATH` and set `RC_TEST_DATABASE_URL` to the maintenance database on that server. Its role needs `CREATEDB` so the test can create and remove a fresh database. Adjust the port and role for your local server.

```sh
export RC_TEST_DATABASE_URL='postgresql://127.0.0.1:5432/postgres?sslmode=disable'
go test -tags=integration -count=1 -v ./tests -run '^TestParticipantAPI$'
go test -tags=integration -count=1 -v ./tests -run '^TestBookingAdmission$'
```

The receipt privacy checks use two synthetic participants. They verify that the owner can list and fetch a receipt, the other participant cannot see it in their list, and fetching its ID returns the same `404` as an unknown ID. The API determines ownership from the verified session cookie and ignores caller-supplied identity headers.

The booking checks exercise admission, rollback, both kinds of conflict, and replay before and after a receipt reaches a terminal state. To run the complete PostgreSQL integration suite as CI does, use `go test -tags=integration -count=1 -v ./tests`.

### Verify concurrent retries and a lost response

With `RC_TEST_DATABASE_URL` and `psql` configured above, run the recovery test against the real HTTP handler and a disposable PostgreSQL database.

```sh
go test -tags=integration -count=1 -v ./tests -run '^TestBookingRecovery$'
```

For concurrent submissions, the test holds the first booking transaction open until PostgreSQL shows the second matching request waiting on it. For a lost response, a test proxy receives `202 Accepted` from the API. An independent SQL query verifies the committed booking before the proxy closes the client connection. The original client receives no HTTP status or receipt. Two clients then retry with the same participant, key, and workshop. Both receive `202` and the original pending receipt ID and `Location`.

In each scenario, PostgreSQL must contain exactly one receipt, one due job for that receipt, and one admission event for it. The workshop still has its one seat because allocation has not run.

## Verify queue claims and retries

Each call to the allocation queue claims at most one job. PostgreSQL selects jobs for pending receipts with `next_attempt_at` at or before the database time, ordered by `next_attempt_at` and then receipt ID. `FOR UPDATE SKIP LOCKED` lets another worker claim the next eligible job while the first is being processed. The caller receives `NoWork`, `Deferred`, or `Completed` after a successful queue operation. Participants see their booking outcome on the receipt.

A temporary failure rolls back the handler's changes to a savepoint while the queue still holds the job lock. The queue stores only a stable diagnostic category such as `database_busy`, increments `failure_count`, and sets `next_attempt_at`. The delay starts at one second, doubles on successive failures, and caps at one minute. An unexpected handler error or cancellation before commit rolls back the transaction. If the commit outcome is uncertain, the caller must ignore the result and let the next poll check the database.

With the disposable PostgreSQL server and `RC_TEST_DATABASE_URL` configured above, run the queue integration test. It uses separate connections to check that a locked job and a future-dated job are skipped. It reclaims the same job once the first one-second delay expires on PostgreSQL's clock and checks that a job scheduled for a 60-second retry is skipped while it is still waiting.

```sh
go test -tags=integration -count=1 -v ./tests -run '^TestAllocationQueue$'
```

## Verify booking decisions and rollback

```sh
go test -tags=integration -count=1 -v ./tests -run '^TestAllocationDecision$'
```

The test fills a two-seat workshop and checks that the next receipt is sold out. It also makes PostgreSQL reject a commit after observing the seat deduction, confirmed receipt, matching event, and removed job inside the transaction. An independent read then sees the original pending receipt, available seat, admission event, and queued job. A later worker call finishes that same receipt.

## Verify the last seat and worker recovery

Use the same disposable PostgreSQL server and `RC_TEST_DATABASE_URL` as the queue tests.

```sh
go test -tags=integration -count=1 -v ./tests -run '^TestAllocation(LastSeat|WorkerRecovery)

On a local test server, connect to the maintenance database with a development role that can create databases. The test creates a separate disposable database to check migration replay, inventory preservation, and the reservation constraints.

```sh
psql -X --dbname=postgres --file=tests/foundation.sql
```

To stop the isolated server started above, use the same shell.

```sh
pg_ctl -D "$rc_pg_dir/data" -m fast -w stop
```

```

The last-seat test starts two workers on separate connections with two pending bookings for one seat. It holds the workshop row until PostgreSQL reports both workers waiting. Either participant can win. The test checks that the two original receipts show one confirmation and one sold-out decision, each has one matching decision event, no seats remain and the queue is empty.

The recovery test builds the worker executable and starts it against a fresh database for each interruption. The workshop has two seats so a second deduction would be visible. The test stops only the worker process it started.

- **Before commit**, a test trigger pauses the job deletion after the seat, receipt and history have changed inside the transaction. The test kills the worker and waits for PostgreSQL to release the job. The original booking must still be pending with both seats available.
- **After commit**, PostgreSQL sends a notification identifying the saved receipt. The test kills the worker on receipt of that notification and checks the confirmed booking before starting a replacement.

In both cases a fresh worker runs with `-once`. The original receipt must be confirmed with one matching decision event, one seat remaining and no outstanding job.

## Run the database smoke test

On a local test server, connect to the maintenance database with a development role that can create databases. The test creates a separate disposable database to check migration replay, inventory preservation, and the reservation constraints.

```sh
psql -X --dbname=postgres --file=tests/foundation.sql
```

To stop the isolated server started above, use the same shell.

```sh
pg_ctl -D "$rc_pg_dir/data" -m fast -w stop
```
