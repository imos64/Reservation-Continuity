# Reservation Continuity

Reservation Continuity is an open-source, self-hosted reservation system maintained by [Imos](https://github.com/imos64). Its first use case is booking a workshop seat. The same capacity model applies to classes and guided tours.

When two people request the last seat and a worker restarts mid-booking, each person should be able to reopen their original receipt and see what happened. Only one receipt can say **Confirmed**. An operator can trace both decisions without changing either booking.

**Project status.** Participants can check workshop availability, submit a booking, and recover the original receipt by retrying with the same key. The Go API records the pending receipt, allocation job, and admission event together in PostgreSQL. The allocation worker confirms a seat when one is available and marks the receipt sold out when the workshop is full. It saves the seat count, receipt, and decision history and removes the job in one transaction. The React client shows workshop availability, saves unanswered requests for retry and follows the original receipt to its final decision. The three-node Kubernetes deployment with PostgreSQL failover is planned. [Book in the browser](web/README.md) · [Try a booking](docs/local-development.md#submit-a-booking-and-recover-its-receipt) · [Run the allocation worker](docs/local-development.md#run-the-allocation-worker)

[Documentation index](docs/README.md)

## Architecture

### Connected system architecture

[![Landscape system architecture showing both browser roles, ingress, the web and API Services, allocation workers, the PostgreSQL writer and three database nodes, failover control, telemetry, off-cluster backups and the optional notification path.](docs/architecture/system-overview.svg)](docs/architecture/system-overview.svg)

Follow a booking from left to right. The browser loads React through `reservation-web` and submits the request through `reservation-api`. The API records a receipt and a job in PostgreSQL. A worker picks up that job through the same writer Service and commits the seat decision. During failover, CloudNativePG changes the database behind that Service, so both clients reconnect using the same name.

The cluster boundary encloses the application and its three database members. Off-cluster backups feed an isolated restore environment. The dotted telemetry lines show the signals operators use to detect a stalled queue or unhealthy replication. The optional outbox and notification dispatcher are a future extension. [Open the full-size architecture diagram](docs/architecture/system-overview.svg)

### Three-node Kubernetes cluster

The self-hosted design uses exactly three schedulable Kubernetes nodes, one per availability zone. Each hosts a control-plane instance, an etcd member, and one PostgreSQL instance with its own persistent volume claim (PVC). The web frontend, API, and worker each have two replicas spread across different nodes. The diagram shows one healthy placement. Kubernetes can move the application pods, and the database primary can change after failover.

![Three-node Kubernetes cluster. Node 1 runs web, worker and the PostgreSQL primary. Node 2 runs web, API and a standby. Node 3 runs API, worker and a standby. Each database member has a dedicated volume.](docs/architecture/cluster-topology.svg)

The PostgreSQL primary streams its write-ahead log (WAL) directly to **both** standbys, giving each node a full database copy. A successful synchronous commit requires a flush on the primary and **at least one** standby. The other standby can briefly lag. Requiring one standby acknowledgment allows writes to continue through the loss of one standby when the other is healthy.

### Service calls for the last workshop seat

Two participants open the same workshop with one seat remaining. The ingress serves the React UI through `reservation-web`. After load, the browser calls `reservation-api` through the same ingress. The API and workers connect to PostgreSQL through the internal `reservation-db-rw` Service, which follows the current primary.

![Booking service calls. Each browser submits a keyed request to the Go API. After a durable database commit, the API returns a receipt. A worker claims the job and commits an outcome. Each browser polls its receipt through the API.](docs/architecture/booking-calls.svg)

Each participant receives a separate receipt. The worker claims a queued job in PostgreSQL and decrements the seat count only if a seat remains. The same transaction records the decision and removes the job. When the last seat is taken, one receipt shows **Confirmed** and the other shows **Sold out**.

If the worker stops before that transaction commits, PostgreSQL releases its lock and another worker can claim the job. If it stops just after commit, the decision is already on the receipt and the job is gone. A browser that loses the original `202` response can replay its `POST` with the same key and recover the same receipt.

### Database failover during booking

In this example, node 1 fails while requests are in flight. CloudNativePG checks promotion eligibility. Once the former primary is fenced and a safe candidate is available, node 2 can become primary. The operator updates the target behind `reservation-db-rw`. The API and workers discard broken connections and reconnect using the same Service name.

![PostgreSQL failover across three nodes. The writer moves from node 1 to eligible node 2 after a safe promotion. Node 3 supplies synchronous acknowledgments, and node 1 later rejoins as a standby.](docs/architecture/database-failover.svg)

Node 3 follows node 2 and supplies the standby flush required to acknowledge new writes. If the cluster cannot prove safe promotion or reach a synchronous standby, acknowledgments wait. Once node 1 is safe to rejoin, CloudNativePG restores it as a standby or it is rebuilt from the current primary. Clients that received no definitive response reconcile their original request by its idempotency key. [CloudNativePG Service management](https://cloudnative-pg.io/docs/1.31/service_management/)

## User experience

The React and TypeScript participant interface lists sessions, shows the most recently observed availability, and explains that a seat is allocated when the receipt becomes **Confirmed**. Before submitting, the browser saves an idempotency key for that signed-in participant and selection. Double-clicks and retries reuse it. A lost response presents **Check my request** and retries the original submission. **My reservations** recovers receipts on another device. The receipt shows the session, receipt ID, acceptance time, and current state (**Pending**, **Confirmed**, or **Sold out**).

The planned operator interface shows pending count, age of the oldest pending request, jobs in backoff, and worker activity. Opening a receipt displays timestamped admission, allocation, and recovery events. An authorized operator can bring forward a pending job's next attempt after fixing its cause. Operators cannot award seats or edit a terminal outcome through this interface.

## HTTP contract

### Available participant routes

The API verifies the `rc_session` cookie and derives the participant identity from its database record. A missing, invalid, or expired session returns `401`. Caller-supplied identity headers do not grant access. A trusted local command issues one-hour sessions for development. [Local session setup](docs/local-development.md#run-the-participant-api)

| Method and path | Caller | Behavior |
| --- | --- | --- |
| `GET /v1/sessions` | Participant | Return sessions, capacity, and observed remaining seats. |
| `POST /v1/requests` | Participant | Send `{"session_id":"workshop-42"}` with an `Idempotency-Key`. After commit, return `202`, the pending receipt, and `Location: /v1/requests/{id}`. |
| `GET /v1/requests` | Participant | List the signed-in participant's receipts. |
| `GET /v1/requests/{id}` | Participant | Return the caller's receipt and current state with `200`. An unknown or unowned receipt returns `404`. |

Send one nonblank `Idempotency-Key` containing up to 255 printable ASCII characters. The UTF-8 JSON body can be up to 8 KiB and must contain exactly one field, `session_id`, with a nonblank string value. An invalid key or body returns `400`.

A replay from the same participant with the same key and decoded `session_id` returns the original receipt and its location. The status is `202` while pending and `200` once the receipt is confirmed or sold out. Reusing a key for a different workshop returns `409`. A second key for the same participant and workshop returns `409` with the existing receipt location. A new booking for an unknown workshop returns `404`.

If the reply is lost, retry with the original key and workshop. The first transaction may already have committed. A `503` response includes `Retry-After`. Once the database is available, a matching retry recovers the original receipt if the first transaction committed, or creates it if the transaction rolled back.

Authenticated responses include `Reservation-Scope`, a stable participant-specific namespace for browser storage. It grants no access. A client may send `If-Reservation-Scope` to prevent a stale tab from acting for a different signed-in participant. A mismatch returns `412` before the API reads or admits a booking. Existing clients can omit this header.

### Planned operator routes

| Method and path | Caller | Behavior |
| --- | --- | --- |
| `GET /v1/operator/requests` | Operator | Filter and page receipts by session, state, or age. |
| `GET /v1/operator/requests/{id}` | Operator | Return the receipt, job status, and event timeline. |
| `POST /v1/operator/requests/{id}/retry` | Operator | Reschedule the existing pending job and record the operator action. Return `200` or `409` if already terminal. |

These routes require operator privileges and return `403` for an authenticated participant without that role.

## Storage model

| Table | Fields and constraints |
| --- | --- |
| `sessions` | Primary key `id`, title, start time, fixed `capacity`, `remaining`. Initialize remaining to capacity. Enforce `0 <= remaining <= capacity`. |
| `requests` | Primary key `id`, session FK, participant identity, idempotency key, canonical payload hash, state, acceptance and decision timestamps, and internal acknowledgment counter. Unique on `(participant_id, idempotency_key)` and `(participant_id, session_id)`. Terminal decisions are immutable. |
| `allocation_jobs` | One row per pending receipt. Primary key and FK `request_id`, next attempt time, failure count, and last error category. Index due time and request ID. |
| `request_events` | Event ID, request FK, event type, time, actor, and diagnostic category. Timeline entries commit with the state transitions they describe. |

**Admission.** Create the pending receipt, due job, and admission event in one transaction. Unique constraints serialize concurrent inserts. On a conflict, resolve the existing row by participant and key, then by participant and session. Only issue a receipt after the write's synchronous commit succeeds. An uncertain commit is reconciled on the eligible primary. A replay that needs a fresh durability acknowledgment performs a WAL-generating update to the receipt's internal acknowledgment metadata and waits for synchronous commit before replying.

**Allocation.** In one short transaction, a worker selects one due job with `FOR UPDATE SKIP LOCKED`, checks its receipt, and runs a guarded inventory update for that session (`remaining > 0`). If a row changes, mark the receipt confirmed. If there is no remaining seat, mark it sold out. Append the decision event, delete the job, and commit. Competing updates serialize on the session row. A crash before commit rolls back all changes and releases the job lock. A crash after commit leaves a terminal receipt and no allocation job. Schedule backoff for transient failures only while the pending job still exists. Workers resume due jobs at startup.

With fixed session capacity, **remaining + confirmed receipts = capacity**. Even when many participants contend for the last seat, at most one can acquire it. The queue allows concurrent workers and makes no promise about arrival order.

If notifications are added, the allocation transaction will also insert an outbox row with a stable event ID. A separate dispatcher will deliver at least once, retry unacknowledged sends, and pass the same event ID on every retry. Consumer deduplication is required for a single visible notification. The receipt remains authoritative.

## Deployment and database recovery

- **Application.** Kubernetes Deployments run the web server, Go API, and workers independently. Run ingress-controller replicas on separate nodes behind a redundant entry point. Route `/` to the `reservation-web` ClusterIP Service and `/v1` to `reservation-api`. Give the Kubernetes API its own highly available endpoint. Workers poll PostgreSQL and need no public endpoint. Apply topology spread and disruption budgets to application replicas. Permit the application and database pods to schedule on these control-plane nodes, and reserve resources for etcd and the control plane. Use separate application identities with scoped database privileges.
- **Database.** Use a CloudNativePG cluster with one primary and two standbys, each in a distinct availability zone on its own persistent volume. Require zone anti-affinity and zone-compatible volume provisioning. Use the operator's read/write Service for receipt reads and mutations. After failover, discard broken connections and reconnect through the same Service.
- **Commit and failover policy.** Acknowledging a booking requires a durable write-ahead log (WAL) flush on the primary and at least one standby. Use PostgreSQL `synchronous_commit=on`. Under `spec.postgresql.synchronous`, set `method: any`, `number: 1`, `dataDurability: required`, and `failoverQuorum: true`. CloudNativePG 1.31 documents failover quorum as experimental. Rehearse primary loss and quorum loss against the pinned operator release. Fence the former primary before restoring writes. If the operator cannot establish a safe promotion or the primary lacks a synchronous standby, new acknowledgments wait. [Replication](https://cloudnative-pg.io/docs/1.31/replication/) · [Failover quorum](https://cloudnative-pg.io/docs/1.31/failover/)
- **Graceful shutdown.** On termination, fail readiness and stop taking new requests or jobs. Give active transactions a bounded drain period. Close connections when the period expires and reconcile uncertain commits by key or job ID. Liveness measures process health separately from database readiness so a database outage does not trigger a restart loop.
- **Disaster recovery.** Archive WAL and take regular base backups in object storage outside the cluster and its volume failure domain. Practice point-in-time recovery into an isolated cluster. Record the last recoverable timestamp, measured restore time, and inventory reconciliation result. A restore from backup has its own recovery point and may need reconciliation against previously issued receipts before accepting traffic. [CloudNativePG recovery](https://cloudnative-pg.io/docs/1.31/recovery/)

## Operations and verification

Expose admission rate and latency, replay and conflict counts, queue depth, oldest due age, terminal outcome counts, and worker retry counts. Correlate API and worker logs by receipt and trace ID. Keep participant identifiers and receipt IDs out of metric labels. Alert on a growing overdue queue, an inventory invariant violation, prolonged absence of an eligible synchronous standby, or stale WAL archives. Check replication and backup state alongside application symptoms before resuming writes.

| Planned run target | What it must demonstrate |
| --- | --- |
| Local development | Serve the UI and API, start a worker, and use disposable PostgreSQL. With dependencies and images cached, a developer can exercise admission, allocation, and retry without a cluster or external broker. |
| Database integration | Race two participants for one seat. Exactly one receipt confirms, the other reaches sold out, and remaining is zero. Concurrent same-key retries create one receipt. Changed payloads and second keys produce the documented conflicts. |
| Recovery integration | Drop an HTTP response after commit. Retry the same key and obtain the original receipt. Terminate the worker immediately before and after allocation commit and check inventory, event history, and job count. |
| Browser acceptance | Submit, refresh while pending, recover a receipt on another device, and see the correct outcome. Verify an unrelated participant cannot read it or access operator controls. |
| Three-zone Kubernetes rehearsal | Stop node 1 under booking load. Verify that the two surviving etcd members retain control-plane quorum, the writer Service selects the promoted database, and all acknowledged receipts can be reconciled. Return node 1 as a standby. Repeat with quorum unavailable and check that acknowledgments pause. |
| Backup rehearsal | Restore into an isolated environment at a selected recovery point, check its receipts and inventory, and report measured data loss and restore time. |

## Project ownership and participation

Imos owns and maintains this independent project. The first design reviews focus on the last-seat race, recovering a receipt after a lost response, and safe database failover. To propose a change, describe the booking scenario, the outcome a participant should see, and a test that would demonstrate it. [Open a project issue](https://github.com/imos64/Reservation-Continuity/issues)

## License

Copyright 2026 Imos. Reservation Continuity is licensed under the [Apache License, Version 2.0](LICENSE).
