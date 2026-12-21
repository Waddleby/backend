# 11 · Deploy one Compose project on a dedicated Linux host

## Future hosted deployments

Keep self-hosting as the default. A first hosted edition could use the same Go services and Apple clients with one deployment per owner. Isolate PostgreSQL, the NATS account or server, the agent runtime and connector credentials per deployment. Keep PostgreSQL authoritative and use NATS for service communication.

Before offering moves between deployments, define a stable workspace ID independent of owners, devices and chats. Preserve it across export and restore of conversations, memory, tasks, schedules and files. Reuse the Compose generator’s configuration for provisioning. Attribute usage, background budgets and concurrency to that workspace without recording conversation content.

Keep provider sign-in inside the adapter. Hosted inference would need a commercial API arrangement and a licensing review. Never pool personal subscriptions. Per-device sessions, billing, managed provisioning, new providers and shared infrastructure are deferred.

## Self-hosted deployment

**Proposed.** Run Docker Engine with its Compose plugin on a dedicated Debian 13 or Ubuntu 26.04 LTS machine. Support Linux amd64 and arm64. Keep the standard daemon, restrict daemon access to host administrators and run every application container unprivileged. Defer rootless qualification until named-volume ownership, resource accounting and socket sharing pass the same tests.

Build on Debian slim to keep one libc and package ecosystem across the Node runtime, Codex and diagnostics. Use the upstream Postgres image with an isolated DB network and named volume. Only the app has a published port, on loopback behind host Tailscale Serve. Use shared Unix sockets for authenticated local service paths. [Image requirements and recovery](../config.md) are part of the release.

Choose nightly encrypted custom-format pg_dump plus an off-box copy and separate deletion journal. The dump also covers [bounded file storage](13-files.md). Call requires no additional container. This accepts up to a day of lost edits and keeps restoration and major upgrades understandable on one machine. WAL archiving adds operational work. Reopen when the owner needs a shorter recovery point or a measured restore exceeds two hours. There is no host failover. A single-box outage pauses all work.
