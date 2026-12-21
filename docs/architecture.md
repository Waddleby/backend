# Personal assistant architecture v4.1

> This document includes the [archived deployment study](archive/). Use the [project README](../README.md) and [current operations guide](../deploy/README.md) for the runnable prototype.


> The [Go implementation decision](decisions/01-server.md) supersedes Node server and queue proposals below. SwiftUI is the native client framework.

12 December 2026 · Proposed for implementation · One owner, one Postgres database, one installation. The word *assistant* is a working name. Everything here describes a target unless explicitly marked verified.

A morning brief, a reply in Purchasing and a card on the phone can refer to the same supplier decision. If the owner replies in mail, the decision closes everywhere. If the mailbox stopped syncing, the brief says when coverage ended. It must never turn an outage into “nothing needs you.”

Start with [milestone 1](plan.md). The implementation contracts are [DDL](archive/schema.sql), [wire formats](protocols.md), [state transitions](state-machines.md), [deployment](config.md), [threat model](threat-model.md) and [tests](testing.md). This revision builds on [v3](../ARCHITECTURE.md) and the research report, especially §§6–7. Pilot defaults are proposed product choices.

## Changes from v3

| v3 assumption or gap | v4 decision and reason |
|---|---|
| Navigation organized around the transcript and inspectors | Give Chat, Tasks and Settings stable routes. The assistant organizes recurring work into reversible topics and maintains a menu status. |
| Generic assistant and voice deferred | A versioned persona controls presentation. Call uses Apple speech and the same Codex text path, so a personal account needs no second AI service. |
| No durable attachment store | Use bounded, content-addressed Postgres blobs so a draft, approved revision and file bytes restore together. |
| API key presented first | Offer personal ChatGPT device-code login in the apps first and protect interactive capacity across plan windows. Keep API keys as the automation alternative. |
| Persistent Codex threads per topic, fork and resume for convenience | Keep conversation continuity in Postgres. Start an ephemeral thread from a scoped manifest for each attempt, including a resumed one. Old rollouts and restored tool lists can bypass a correction or narrower grant. |
| Decline commands to confine reads to a workspace | The installed schema lacks the proposed read roots. Approvals only cover requests actually emitted. Disable built-ins, verify effective capabilities and isolate the host. Drop coding and signed-in browsing from v1. |
| Experimental tools as a prerequisite, implicit fallback to MCP | Pin 0.177.1. Make tool-free assessment work first. If tool negotiation fails, block tool profiles visibly. A second tool path would require a second authorization review. |
| Secretless worker that connects to Postgres and handles device codes | Give the worker local sockets only. Broker owns a restricted work pool. Sign-in has a separate owner-only control path to sandboxd. No model key, connector token, login code or DB password crosses the worker. |
| A gate that never sees untrusted content | Broker connector parsers necessarily see it. Validate normalized fields, handle bodies as untrusted data and isolate the deterministic decision function from prompts. Limit tools to reads and proposals. |
| Ambiguous boundary between pending and dispatched | Commit dispatch ownership before I/O. A lost receipt means unknown. Permit a real connector write only after proving its receipt and reconciliation contract. Otherwise open the provider for the owner. |
| Token updates imply a hard dollar ceiling | Reserve before work, meter actual usage and stop on missing accounting. A running turn can overshoot. There is no assumed provider-side hard cap. |
| Attention defaults lack race and deadline handling | Deduplicate by material change, record coverage, group by decision, bound deferral and recheck at send. Separate APNs acceptance from device receipts. |
| Notification extension must fetch content, direct APNs option | Only an opaque relay wake or push disabled. Always sync on foreground. A phone may be offline. No extension is required for correctness. |
| Archive a thread to forget, restore a journal from the same backup | Erase local derivatives, rotate the sync epoch and replay a separate, newer deletion log before opening a restored database. Archive is not erasure. |
| Three real connectors and two deployment paths in the first milestone | Prove a week of repeatable, offline observation with fakes, then one live read path. Ship Compose on a dedicated Linux machine first. Add integrations only after their failure tests. |
| Automatic promotion after a week and an open UI framework choice | Require explicit enablement of inferred rules. Start with Codable cards and a small read-only component catalog. No generated approval controls. |

## Decisions

[01 Server](decisions/01-server.md) · [02 Monorepo](decisions/02-repository.md) · [03 Queue](decisions/03-queue.md) · [04 Isolation](decisions/04-isolation.md) · [05 Relay](decisions/05-relay.md) · [06 Retention](decisions/06-retention.md) · [07 Name](decisions/07-name.md) · [08 Sign-in](decisions/08-sign-in.md) · [09 Effects](decisions/09-effects.md) · [10 Sync](decisions/10-sync.md) · [11 Deployment](decisions/11-deployment.md) · [12 Persona](decisions/12-persona.md) · [13 Files](decisions/13-files.md) · [14 Call](decisions/14-call.md) · [15 Topics](decisions/15-topics.md).

## Processes and trust

```text
iPhone / Mac ─── HTTPS + WSS ─── app ─── owner RPC ─── broker ─── providers
      ↑                           │                     │  └───── relay → APNs
      └──────── opaque wake       └── Postgres 19 ──────┤
                                                         │ work RPC
                                 worker ─────────────────┘
                                    │  JSONL bridge
                                sandboxd ── stdio ── codex app-server
                                    │
                                egress ─── OpenAI
```

- **App** terminates authenticated device sessions behind a TLS ingress. It serves snapshots, deltas, chat input and device presence. It forwards signed owner decisions to a separate broker listener. No OAuth client secret, refresh token or APNs credential. Browser OAuth callbacks pass an opaque one-use code and state straight to the broker without logging.
- **Broker** alone owns connector secrets, encryption keys, cursors, raw events, grant and policy mutations, exact approvals, operation dispatch and relay credentials. It authenticates owner commands independently. It supplies scoped work, validates every tool request, commits changes, enforces pause, quota and delivery limits. Separate SQL pools for broker, worker operations and queue. No free-form query endpoint.
- **Worker** computes schedule candidates, prechecks, matching, context ranking, attention outcomes and device routing. It is the only inference client. Broker registers one expiring run with the supervisor for each approved inference lease. Worker drives app-server, handles server requests and returns proposals. Broker validates revisions, scope and authority even on the internal path. A worker may see private content. It is never trusted to assert user intent.
- **Agent host** runs a pinned sandbox supervisor and one app-server child at a time. One fresh home, working directory and process per attempt. Only OpenAI authentication here. Replacing a host may require reauthentication. No writable mounts from app or broker. The egress proxy allows only required OpenAI destinations. Browser isolation is specified separately and disabled in v1.
- **Postgres** owns all acknowledged state. Time comes from the database. A queue message, in-memory event, APNs request, model transcript or client cache may disappear. All can be recovered or reconciled using the ledger. The independent deletion log is a monotonic restriction on restored data.
- **Relay** is outside the installation. The app publisher holds APNs credentials there. It cannot read the conversation or connect back to the box.

## What runs continuously

1. Owner pairs a device and confirms a per-account receipt listing scope, purpose, exclusions, allowed model processing, retention and preview window. Default proposal is today's selected calendar and 24 hours of direct mail. Preview, ongoing background, on-demand access, historical import, learning and execution are separate grants. Start with no grants. A preview never enables a watch. Exclude local-only content before model selection. Offer an optional, volume-estimated 60-day backfill.
2. Broker ingests only authorized scopes. Record the account, stable object and revision, provider and arrival times, initiating identity, causal chain, grant revision and coverage. A page commit stores events and resumable progress atomically. Advance the high-water cursor only after all pages. Publish a new baseline in one switch. No inference from an incomplete initial read or transiently empty rebuild. Acknowledge transport after durable insert. An exact echo links a receipt, a human reply on the same thread creates new evidence. Cap causal depth at four, then show one diagnostic.
3. Start with polling selected mail every five minutes and selected calendars every ten. Reconcile on startup and after a gap. A [Gmail history 404](https://developers.google.com/workspace/gmail/api/guides/sync) requires a scoped resync. On [Calendar 410](https://developers.google.com/workspace/calendar/api/guides/sync) rebuild that calendar in staging, suppress cancellation inference and mark the old view stale. For [Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/) deduplicate envelope delivery separately from event identity. Repair allowed history after a disconnect, preserve unrecoverable gaps. A long outage never silently switches accounts. No inbound provider webhooks required.
4. Persist a routine version and its first occurrence together. Derive deterministic trigger keys from civil time, event revision, crossing or owner command. Combine timers and relevant events under one commitment lock. Claim a single response owner across handlers. Run typed filters before any inference. A due alarm works without a model. See [the complete algorithms](state-machines.md).
5. For a qualifying attempt, reserve cost, acquire a generation and persist a manifest. Start fresh Codex with only its profile's tools. The model runs its own turn. There is no application model loop. A background turn ends in a validated assessment. A deterministic primary attention policy chooses silent, record, update, brief, decision or interrupt. A direct answer returns to the originating conversation. A question parks without holding compute.
6. Commit the result, decision reason, dependency edges, next wake and sync references in the same transaction. The delivery router can defer, group or suppress a push. Device receipts and resolution change the same living object across views. Revalidate an external action separately even if the related card has been seen.

## Conversation, context and memory

One conversation opens in **Chat**. Its permanent internal topic UUID is returned at pairing and sync. Named topics organize work within that conversation. Chat may reference a topic object without copying its transcript. A topic sets the default retrieval scope. An explicitly private topic imposes an exclusion. A reply, a commitment and an item each have a canonical ID. Denormalized title and excerpt caches are disposable derivatives. iPhone, including the folding layout, and Mac share one Swift sync actor per account. There is no hardware-specific wire protocol.

| Logical memory | Primary records and write authority |
|---|---|
| Profile and instructions | User-confirmed facts and policy. Owner edits supersede immediately. |
| Topic notes and decisions | Bitemporal facts with scope, trust, confidence, audience and evidence. Conflicts go to review. |
| Responsibilities | Commitments, routine versions, checkpoints, deadlines and receipts survive attempts. |
| Working notes | Attempt-only evidence and outputs, expire by default. No implicit promotion. |
| Archive | Permitted source versions and conversation under [retention](decisions/06-retention.md). |
| Derived views | Brief, editable projections, search indexes and drafts. Rebuild from authorized records. |

Assemble context by account, purpose, identity, topic and intended audience **before** ranking. Resolve exact references and latest corrections, then scoped Postgres text search. Start with a 12,000-input-token target, reserve 25% for tool results and constraints, trim excerpts first and flag truncation. Triage gets just an event excerpt, deadline, prior disposition and rules. Chat gets recent relevant exchanges and linked commitments. Briefs get changed evidence, gaps and open decisions. Resume gets verified progress and changed dependencies. Separate the externally shareable date from the private reason in different facts and generation contexts. A review does not authorize disclosure of unrelated sources.

Persist the input IDs, revisions, purposes and inclusion reasons before model exposure, append tool reads before returning them, then seal the manifest. Dependents inherit **all** inputs unless a narrower separately generated output proves independence. Traverse reverse edges on changes. Block publication and dispatch on stale revisions, revoke dependent approvals and schedule repair. Query both valid time and recorded time for historical answers. No embeddings, autonomous consolidation, graph service or prompt history store required. See [erasure and recovery](threat-model.md).

## The owner experience

The native design handoff (Apple repository, `design/swiftui-structure.md`) supplies scene ownership, folding, review and offline behavior. The product revision replaces its earlier navigation. Each scene keeps its selected topic, task, draft and scroll anchor. The process-wide sync actor owns sessions and the cache.

- **Chat** shows a menu of pinned and active topics with an icon, one status line and unread or attention indicators. For recurring subjects or multi-step assignments the assistant can create up to two topics per rolling day and keep eight assistant-created topics active. After all work is resolved, an unpinned topic may close automatically following seven quiet days. The [lifecycle rules](state-machines.md) specify exceptions, merge and undo. Tapping its avatar inside a topic opens name, purpose, notes, selected sources and a filtered Tasks view. Every assistant change leaves a quiet, undoable Chat entry. User-created topics, pins and reopen decisions take precedence.
- **Tasks** is a live query over commitments. Working, Waiting on you, Scheduled and Recently done share the canonical IDs used by chat, approvals and the Mac inspector. No second task table.
- **Settings** opens with cached usage and connection health, then persona, memory, schedules, routines, watches, activity including silence, sources, rules and permissions. All editable state has history. Undo creates a compensating revision. Receipts stay truthful, corrections attach to the record, and the app explains which consequences cannot be reversed. Only a signed owner gesture on a paired device can change permissions.
- **Call** is a primary action from any destination. Keep the originating topic as metadata. Each call has a separate transcript and Codex context. Only one recap per completed call enters Chat. Apple recognizes speech locally and speaks streamed response sentences. Only finalized text enters the ordinary Codex request path. The initiating client owns the microphone and playback. No audio reaches the box. See [ADR 14](decisions/14-call.md) for latency and platform limits.

The assistant has one [versioned persona](decisions/12-persona.md), separate from account identity and permissions. Built-in characters render natively with adjustable palette and motion. Custom images and attachments use the same [bounded file store](decisions/13-files.md) with separate purposes. Record the persona revision in every model run. Begin the next Codex thread with freshly compiled style instructions and authorized topic context. Never replay a stale persona from a retained model thread. A transient status stream drives idle, listening, thinking, background work, needs-you and speaking animation independently of durable history.

## Dedicated Linux deployment

[Compose](archive/compose.yaml) is the sole v1 deployment. Run Docker Engine directly on a dedicated Linux VM or physical server. Mac and iPhone are clients only. [Host installation](config.md) covers sizing, systemd, recovery and checks. [Versions](versions.md) pins stable tools and dual-architecture images. [ADR 11](decisions/11-deployment.md) sets the backup and packaging tradeoffs. Linux arm64 and amd64 are equal test targets.

Personal installs offer managed ChatGPT device-code sign-in first. API keys remain available and are recommended by OpenAI for automation. No automatic fallback between billing modes. A persistent auth-only volume is separate from disposable attempt homes. The [budget gate](state-machines.md) reserves interactive headroom across plan windows and token limits. It keeps deterministic reminders working when inference stops.

## Future: Kubernetes

Keep configuration env-first with `*_FILE` secrets, health endpoints and stateless services. Keep Compose-specific wiring outside application logic.

## Release boundary and uncertainties

v1 includes on-device Call, persona and topic management, read-only mail, calendar and selected Slack scopes, topic chat, explainable briefs, reminders, watches, suggestions, native decisions, drafts and provider handoff. A first mediated write is conditional on [ADR 09](decisions/09-effects.md). Keep a fake effect connector for conformance even if no provider qualifies. Defer web research, browser takeover, code execution, autonomous learning, custom HTML, general dashboards, other CLIs and ACP. Use a concrete Codex client for start, stream, reply, steer, interrupt, usage and close. Consider a runtime interface only when a second backend is needed.

Verified offline against [OpenAI's app-server reference](https://developers.openai.com/codex/app-server) and local generated bindings. This establishes shapes, not the available model list, live tool behavior, mobile delivery latency, isolation on a given kernel, provider reconciliation or actual cost. [Testing](testing.md) separates these gates. Ship no claim of guaranteed delivery, absolute spend limits, or erasure from third-party systems.
