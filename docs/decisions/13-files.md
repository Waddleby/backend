# 13 · Store bounded files in PostgreSQL

**Proposed.** Store small files in `blobs.bytes` with a server-computed SHA-256 primary key. Reference them through distinct, purpose-scoped `files(id,rev)` records. Each avatar, message or draft binds the exact revision. The file ID carries no authority. Deduplication never crosses the installation and cannot reveal whether a digest already exists.

At one-user scale this keeps bytes, revisions, erasure and recovery in one database snapshot. An independent content-addressed volume would require coordinated checkpoints and orphan reconciliation. Accept WAL growth and slower nightly dumps. Limit normalized avatar PNG to 2 MiB, each attachment to 10 MiB and the active installation to 2 GiB of distinct blobs initially. Reject oversized uploads with the current limit. Revisit a volume if the measured two-hour recovery target fails.

Only broker reads blob bytes. All file transfers use authenticated HTTPS. Push, sync, logs and model context carry no bytes. Back up using the existing whole-database dump. Verify content hashes, file references and shared-blob erasure after restore. Purge a physical blob only after its final authorized file reference is removed.
