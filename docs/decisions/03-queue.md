# 03 · Use pg-boss to wake work

> The [Go implementation decision](01-server.md) supersedes Node server and queue proposals below. SwiftUI is the native client framework.

**Proposed.** Pin [pg-boss 12.41.0](https://pgboss.io/) with PostgreSQL 19. Run it in a broker-owned adapter with its own schema and login. Use one queue, `ready`, containing only an occurrence UUID and generation. The durable schedule and retry policy stay in the domain tables.

Insert an outbox row with the occurrence. Every second a broker loop claims due outbox rows with [SKIP LOCKED](https://www.postgresql.org/docs/17/sql-select.html), uses a short transaction to move their retry time 30 seconds ahead and commits. It then sends the jobs and records enqueue completion. A crash between enqueue and commit can duplicate jobs. The consumer conditionally marks the matching occurrence ready, then acknowledges. A 30-second scan also marks overdue rows ready and repairs lost nudges. Worker long-polls the work socket. Lease acquisition is a second, atomic check.

Use short transport retries for database errors only. Never put provider dispatch, approval expiry or a human wait inside a queue handler. Use deterministic fake nudges in replay. This keeps Redis out of the install, at the cost of an additional schema migration. If pg-boss is unavailable, surface degraded latency and keep the repair scan working.
