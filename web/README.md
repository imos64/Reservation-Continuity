# Workshop booking in the browser

The React and TypeScript client talks to the [participant API](../README.md#http-contract) through same-origin `/v1` requests. Participants can choose a workshop, recover an unanswered booking with **Check my request**, and follow a receipt through **My reservations**. Dates and times are shown in UTC. Availability is the last count returned by the API. Only a **Confirmed** receipt secures a seat.

## Run the web client

Use Node.js 24 and npm. Start the [Go API with a disposable development database](../docs/local-development.md#run-the-participant-api) and leave it running. From the repository root, run the following in a separate shell.

```sh
cd web
npm ci --ignore-scripts
npm run dev
```

Open `http://127.0.0.1:5173`. The Vite proxy forwards `/v1` to `http://127.0.0.1:8080`. Set `RC_API_ORIGIN` before starting Vite if the development API listens on a different loopback port.

Use the trusted [session command](../docs/local-development.md#run-the-participant-api) for a synthetic participant. In the browser's cookie editor for the development origin, add the `rc_session` cookie with the value following the equals sign, path `/` and HttpOnly enabled. Reload the page. Keep the value private. The web client has no login or session issuance endpoint.

1. Choose **Introduction to pottery** and select **Request a seat**. With the worker stopped, the receipt shows **Pending**.
2. [Run the allocation worker](../docs/local-development.md#run-the-allocation-worker) against the same database. The open receipt checks its own ID every two seconds until a decision arrives.
3. In a fresh browser profile, issue a new session for the same participant, set its cookie and open **My reservations**. Check the original receipt ID and decision.

`npm run build` checks the client types and writes static assets to `web/dist`. Serve those assets at `/` and route `/v1` to the API on the same origin. Use HTTPS outside loopback.

## How retries work

The browser saves a random key in local storage before sending a booking. The storage name includes the verified participant's scope and workshop ID. A missing reply or a temporary failure leaves that key available across reloads. **Check my request** reuses it even if the latest seat count changed. If the browser cannot persist a key, it sends no booking.

Once the API identifies a receipt, the browser removes the unresolved key and links to the receipt by ID. Another browser can recover it from the account's receipt list without sharing local storage. If a different browser already submitted this workshop with its own key, the client follows the API's existing receipt location.

## Run the browser checks

[Participant browser checks](../.github/workflows/participant-web.yml) creates a fresh PostgreSQL database on a GitHub-hosted runner, builds the application and launches Chromium. Screenshots use synthetic data. The test exercises a lost HTTP reply after admission, a reload and double-click, recovery under a second session, both last-seat outcomes, receipt privacy and an account change in a stale tab. It also verifies that blocked storage prevents submission and that a temporary outage preserves the retry key for the right participant and workshop.

To reproduce locally, use a **new, empty loopback test database** for every run. The tests issue sessions, book workshops and run the worker. Keep other workers stopped on this database so the test controls when decisions happen. Start at the repository root with PostgreSQL client utilities, Go, Node.js and the environment variable `DATABASE_URL` pointing at that database.

```sh
psql -X --dbname="$DATABASE_URL" --file=db/setup.sql
psql -X --dbname="$DATABASE_URL" --file=web/tests/workshop.sql
export RC_BIN_DIR="$(mktemp -d)"
go build -o "$RC_BIN_DIR/" ./cmd/...
export RC_HTTP_ADDR=127.0.0.1:19091
export RC_API_ORIGIN="http://$RC_HTTP_ADDR"
"$RC_BIN_DIR/reservation-api" &
server_pid=$!
trap 'kill "$server_pid" 2>/dev/null || true' EXIT
cd web
npm ci --ignore-scripts
npm run build
npx playwright install chromium
npm test
```

Playwright starts the preview server on `http://127.0.0.1:4173` and uses independent browser contexts with real synthetic session cookies. The preview server stops after the suite. Stop the development API when finished and discard the test database.
