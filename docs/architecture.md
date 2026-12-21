# Waddleby backend

One installation serves one owner. The [browser client](../console/web/) ships with the API. Paired clients share the same conversations, schedules and approval records.

![API, worker, agent and their storage and messaging boundaries](images/architecture.svg)

## Follow a request

1. The [API](../api/) accepts a message over the [v1 client protocol](../contracts/client/v1/README.md). The [chat store](../chat/) records the owner’s input in PostgreSQL. After reconnecting, the client can retry with the same command ID.
2. The [worker](../worker/) claims work and selects the relevant context. The [agent](../cmd/agent.go) receives scoped work over [NATS](../bus/). See [how the roles choose a model](../deploy/agents.md).
3. The connector gateway checks account and tool permissions. An external write waits for the owner to review the specific proposal. [Pending decisions](../deploy/chat.md#pending-decisions) describe the client’s part in approval.
4. PostgreSQL holds the outcome and revision references. The API and worker share the [content volume](../deploy/content.md). Clients catch up using persisted state when a notification is missed.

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
