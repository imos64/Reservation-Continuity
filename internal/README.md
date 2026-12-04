# Internal Go packages

- [participantapi](participantapi/) serves workshop availability and booking receipts for signed-in participants. It verifies the `rc_session` cookie and limits receipt queries to the participant who owns them.

For a local walkthrough with PostgreSQL and a development session, see [Run the participant API](../docs/local-development.md#run-the-participant-api).
