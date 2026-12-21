# Reservation Continuity documentation

The [system overview](architecture/system-overview.svg) shows how a booking moves from the browser to PostgreSQL. Use the diagrams below to follow a specific request, inspect node placement, or trace a database failover.

## Architecture diagrams

| Diagram | What it shows |
| --- | --- |
| [Connected system](architecture/system-overview.svg) | Frontend, ingress, Go services, PostgreSQL, monitoring, and off-cluster backups. |
| [Kubernetes cluster](architecture/cluster-topology.svg) | Application pods, database members, and persistent volumes across three nodes. |
| [Booking service calls](architecture/booking-calls.svg) | Two participants request the last seat and use their receipts to retrieve the outcome. |
| [PostgreSQL failover](architecture/database-failover.svg) | The primary goes offline, a standby takes over, and clients reconnect to the writer Service. |

[Set up the local PostgreSQL database](local-development.md) to create a one-seat workshop and two synthetic participants.

[Run the React client and Chromium checks](../web/README.md) to book a workshop, recover a receipt on a second device and verify the last-seat race.

## Engineering reference

- [HTTP API](../README.md#http-contract) covers endpoints, receipt states, idempotency keys, and retry behavior.
- [Storage model](../README.md#storage-model) explains how receipt, inventory, and job updates commit together.
- [Deployment and database recovery](../README.md#deployment-and-database-recovery) describes replication, promotion, backups, and point-in-time recovery.
- [Operations and verification](../README.md#operations-and-verification) lists monitoring signals and the scenarios used to verify the design.
