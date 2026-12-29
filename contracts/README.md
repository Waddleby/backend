# Wire contracts

For the owner-facing API, start with the [v1 design and review gates](client/v1/README.md). The [OpenAPI entry point](client/v1/openapi.json) and [socket frames](client/v1/websocket.schema.json) share request and response types. Run `node contracts/client/v1/check.mjs` from the backend directory. 

## Component checks

Run `pnpm test:contracts` at the workspace root after installing the Node dependencies. No login is required.

- [Examples](examples.json) supply the inputs for the standalone schemas. The larger [tool catalog](tools.json) describes the planned service.
- [Client cases](client-cases.json) are shared JSON for client and server tests. The Apple repository checks its speech APIs separately with `sh test-speech-api.sh`.

The Apple and Kotlin clients move in lockstep with the current v1 schema.
