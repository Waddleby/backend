# Waddleby backend

One installation serves one owner. The [browser client](https://github.com/Waddleby/app-web) runs in its own container. A proxy joins it with the API at one address, see [decision 22](decisions/22-web-container.md). Paired clients share the same conversations, schedules and approval records.

![API, worker, MCP gateway, agent and their storage and messaging boundaries](images/architecture.svg)

## Follow a request

1. The [API](../api/) accepts a message over the [v1 client protocol](../contracts/client/v1/README.md). The [chat store](../chat/) records the owner’s input in PostgreSQL. After reconnecting, the client can retry with the same command ID.
2. The [worker](../worker/) claims work and selects the relevant context. The [agent](../cmd/agent.go) receives scoped work over [NATS](../bus/). See [how the roles choose a model](../deploy/agents.md).
3. The worker routes tool requests over NATS to the [MCP gateway](../gateway/). It checks account and tool permissions for built-in APIs and MCP servers. An external write waits for the owner to review the specific proposal. [Prompts](../deploy/chat.md#prompts) describe the client’s part in approval.
4. PostgreSQL holds the outcome and revision references. The API and worker share the [content volume](../deploy/content.md). Clients catch up using persisted state when a notification is missed.

## Service boundaries

Run one `waddleby gateway` process per installation. It shares a build with the API and worker. Only the API accepts client traffic, including the existing OAuth callbacks and webhook URLs. The API authenticates owner and device requests before forwarding connector operations. The gateway verifies callback state and webhook signatures.

[Separate NATS subjects](../deploy/prepare.py) carry API decisions, worker tool requests and gateway requests for [worker persistence](../gateway/state.go). The worker writes the approval journal in PostgreSQL. The gateway restores it before serving requests and rechecks grants before dispatch. An interrupted write with an unknown outcome is marked unconfirmed for inspection. The gateway has no database login or content mount.

If the gateway stops, chat history remains available. Connector controls can return HTTP 503. Check [service health and upgrades](../deploy/readiness.md) before retrying.

## Find the source of truth

| Question | Start here |
| --- | --- |
| What ships? | [Verified releases](../deploy/releases.md), [Dockerfile](../Dockerfile) and [Go module](../go.mod) |
| How do I operate it? | [First start and diagnostics](../deploy/readiness.md), [Compose](../compose.yaml), [Kubernetes](../deploy/helm/waddleby/README.md) |
| What can each service access? | [Trust boundaries](threat-model.md), [connector permissions](../deploy/connectors.md) |
| What happens when work is interrupted? | [Conversation updates](../deploy/chat.md#conversation-updates), [scheduling](../deploy/chat.md#scheduling), [recovery](../deploy/content.md#paired-backup) |
| Where are the protocol and storage definitions? | [Contracts](../contracts/README.md), [migrations](../migrations/), [memory](memory.md) |
| How do I make and verify changes? | [Contributing](../CONTRIBUTING.md), [CI and releases](ci.md), [evaluations](../evals/README.md) |

## Decisions and history

- [Go services and SwiftUI clients](decisions/01-server.md)
- [Repository boundaries](decisions/02-repository.md)
- [Topic authority](decisions/15-topics.md)
- [Background work on new topics](decisions/16-topic-initiative.md)
- [Revisiting existing projects](decisions/17-conversation-updates.md)

The [original design studies](https://github.com/Waddleby/backend/tree/v0.1.0-beta.1/docs) preserve the earlier deployment experiments and proposals, including decisions 03–14. Their example configuration, schema and scripts describe a different stack. Use the guides above for a running installation.
