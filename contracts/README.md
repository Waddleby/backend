# Wire contracts

For the owner-facing API, start with the [v1 design and review gates](client/v1/README.md). The [OpenAPI entry point](client/v1/openapi.json) and [socket frames](client/v1/websocket.schema.json) share request and response types. Run `node contracts/client/v1/check.mjs` from the backend directory. This check is independent of the provider CLI.

## Provider and component checks

Run `pnpm test:contracts` at the workspace root after installing Go as specified in [go.mod](../go.mod), installing dependencies and putting the Codex version in [codex.lock.json](codex.lock.json) on PATH. No login is required. The check uses an empty temporary Codex home and discards generated outputs after validation.

- [Wire cases](codex-cases.json) are validated against the generated experimental JSON schemas and compiled as literal assignments to generated TypeScript types. Both stable and experimental outputs must retain optional developer instructions. The observe tool set and assessment shape must match the fixtures. The runner also records outbound requests and tool replies from both the fixture and interactive Go clients and validates them against the generated schemas. The offline observe peer accepts only `suggest_wake`. The larger catalog describes the planned service. [Examples](examples.json) supply the standalone schema inputs.
- [Client cases](client-cases.json) are shared JSON for client and server tests. The speech probe in the Apple repository has separate [Xcode checks](../docs/testing.md).
- The [Go dependency check](boundary_test.go) inspects the actual command graphs for Linux amd64 and arm64 with cgo disabled. It keeps the protocol packages independent of database drivers and third-party libraries, and keeps NATS, MCP and inference clients out of the API, worker and chat packages. The shared `waddleby` binary includes all production roles. Compose controls which resources each process receives.


For upgrades, generate fresh files using [the contract runner](check.mjs) and review the protocol and fixture changes before replacing hashes. Stable and experimental hashes cover raw aggregate JSON files. The types hash covers sorted relative paths and bytes of all generated TypeScript files with NUL delimiters after each path and body. Catalog and case hashes cover JSON reserialized by Node without whitespace. Keep the version in [config.schema.json](config.schema.json) in sync.

The Apple and Kotlin clients move in lockstep with the current v1 schema.
