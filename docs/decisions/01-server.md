# 01 · Go backend and native SwiftUI clients

**Accepted.** Use Go for the Linux services and pgx for explicit PostgreSQL transactions. The [Go module](../../go.mod) and [builder](../../Dockerfile) pin the current implementation. A single static assistant binary runs the fixture commands. A second binary implements the offline JSONL peer. The final image contains just these binaries. SwiftUI is the client framework on both iOS and macOS.

Use the pinned Codex CLI to generate JSON Schema and TypeScript during protocol checks. Compare the generated files with approved hashes, compile example frames against upstream types, and exercise Go decoding separately. Node and pnpm stay in the contract development toolchain. The Go dispatcher only implements the fixture subset today.

This supersedes the TypeScript, Fastify and node-postgres proposal. The pg-boss proposal is deferred. Evaluate a Go scheduler against the existing PostgreSQL outbox and occurrence tables before introducing another runtime. Keep leases separate from inference and isolate the live agent from database credentials.
