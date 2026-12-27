# Wire contracts

For the owner-facing API, start with the [v1 design and review gates](client/v1/README.md). The [OpenAPI entry point](client/v1/openapi.json) and [socket frames](client/v1/websocket.schema.json) share request and response types. Run `node contracts/client/v1/check.mjs` from the backend directory. 

## Component checks

Run `pnpm test:contracts` at the workspace root after installing Go as specified in [go.mod](../go.mod) and the Node dependencies. No login is required.

- [Examples](examples.json) supply the inputs for the standalone schemas. The larger [tool catalog](tools.json) describes the planned service.
- [Client cases](client-cases.json) are shared JSON for client and server tests. The Apple repository checks its speech APIs separately with `sh test-speech-api.sh`.
- The [Go dependency check](boundary_test.go) inspects the actual command graphs for Linux amd64 and arm64 with cgo disabled. It keeps the protocol packages independent of database drivers and third-party libraries, and keeps NATS, MCP and inference clients out of the API, worker and chat packages. The shared `waddleby` binary includes all production roles. Compose controls which resources each process receives.

The Apple and Kotlin clients move in lockstep with the current v1 schema.
