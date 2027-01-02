# Proactive assistant — architecture v3

> The Codex app-server described below was replaced in December 2026. The agent now calls the Responses API with the owner’s ChatGPT plan. See [plan setup](deploy/plan.md).
>
> This document describes the broader target design. For the implemented services, see the [runtime layout](README.md#backend-layout), [agent roles and wake behavior](deploy/agents.md), [memory contract](docs/memory.md) and [deployment guide](deploy/README.md).

11 December 2026 · Single user, self-hosted (one box or one Kubernetes namespace) · **v1 ships OpenAI-only on the Codex app-server** · SwiftUI apps for iPhone and Mac

The project research report covers internals, attention and scheduling, silence versus interruption, memory and context, and native UI. The name `assistant` is a placeholder; it sets the env prefix `ASSISTANT_` and the image names.

## 1. What changed since v2

| Change | Why |
|---|---|
| **The runtime is the Codex app-server.** The worker no longer runs its own model loop. It drives `codex app-server` over JSON-RPC: threads, turns, streamed items, approvals, structured output and dynamic tools. v1 is OpenAI-only. | Your decision. The app-server is the integration surface OpenAI builds rich clients on. |
| **Agent hosts replace code sandboxes.** Each host runs one `codex app-server` process with its own `CODEX_HOME`, and Codex executes its tools there. The browser stays in its own sandbox. | Codex runs commands next to itself, so that machine must be disposable and hold no connector secrets. |
| **Four decisions instead of two:** *wake → investigate → surface → deliver*, each with its own mechanism. | Dots, Duet, Muse and Grok each invest in different stages, and treating them as one decision causes both noise and misses. |
| **The agent chooses its next wake** inside limits enforced by the scheduler. Each responsibility knows what it's waiting for and the latest moment an intervention is still useful. | A dot can decide when to pause and wake up again. |
| **Only the primary assistant decides to interrupt.** Every background run ends with a structured assessment, and a central attention policy picks one of six outcomes. | Dots research agents report back to the primary dot. Muse evaluates results after the work. OpenMausBot keeps delegated completions quiet. |
| **Delivery tracks the device and the moment.** Each item records delivered, seen, acknowledged and resolved. If you're active on the Mac, the phone stays quiet. Interruptions wait for a pause, up to their latest useful time. | Grok's desktop-aware escalation, Duet's 10 Dec "wait for a natural pause" update, and Microsoft Research's bounded deferral. |
| **Memory has six layers,** a context manifest for every run, and dependency tracking. A correction invalidates drafts and approvals built on the old fact. Knowing something is separate from being allowed to disclose it. | Duet, dots and Muse memory docs, and OpenDuet's revision tracking and forget journal. |
| **Native SwiftUI clients.** Messages reference living objects. Dynamic UI comes from server-sent component JSON rendered natively. Approvals always use fixed native views. | Muse artifacts versus its deterministic approvals, Grok Pages, json-render for SwiftUI, and A2UI. |
| **Push goes through a relay with no content in the payload.** | Self-hosters can't hold the App Store app's APNs key. |
| **Other agent CLIs are evaluated and deferred.** Antigravity, Muse Code, Grok Build and Claude Code come later behind one adapter interface (§8). | v1 scope, and because their terms favor API keys for automation. |

## 2. Principles

1. **Postgres is the source of truth.** Codex threads and workspaces are a rebuildable cache, and compute is disposable.
2. **Commitments are the unit of responsibility.** Channels and apps are views of them, and runs are disposable attempts.
3. **Wake cheaply, investigate selectively, and think hardest about whether to interrupt.**
4. **Silence is a result, and you can inspect it.** For example: "Checked through 11:28 · nothing needs you · next 15:30."
5. **Only the primary assistant talks to you.** Workers report to it.
6. **The agent manages attention, and only you grant permissions.** Enforcement lives in code, in a process that never sees untrusted content.
7. **Every outbound effect has an operation ID.** It ends as `sent`, `failed` or `unknown`, and is never silently sent twice.
8. **Every output records what it was built from.** Context manifests make "why did you think that?" answerable, and make corrections propagate.
9. **Infrastructure config lives in env. Behavior lives in the database,** visible and editable in the apps.

## 3. System overview

```
            iPhone / Mac apps (SwiftUI) · push via relay · voice (later)
                                 │ HTTPS + WSS (Tailscale or ingress)
┌────────────────────────────────┴─────────────────────────────────────┐
│ app: API · living-object sync · presence · Inspector data            │
└────────────────────────────────┬─────────────────────────────────────┘
                                 │
┌────────────────────────────────┴─────────────────────────────────────┐
│ Postgres + pgvector: ledger · events · memory · manifests · queue    │
└────────────────┬──────────────────────────────────┬──────────────────┘
                 │                                  │
┌────────────────┴─────────────────┐  ┌─────────────┴──────────────────┐
│ worker · orchestrator · no keys  │  │ broker · trusted, holds keys   │──> Gmail · Calendar · Slack
│ scheduler · router · prechecks   │  │ connectors · credentials       │──> push relay / APNs
│ attention · context manifests    │  │ policy gate · operations       │
│ app-server client · tool router  │──│ browser broker · push sender   │
│ delivery router                  │  │ assistant tools API            │
└────────────────┬─────────────────┘  └─────────────┬──────────────────┘
                 │ JSON-RPC over stdio (sandboxd)   │ restricted browser commands
┌────────────────┴─────────────────┐  ┌─────────────┴──────────────────┐
│ agent hosts                      │  │ browser sandboxes              │
│ codex app-server · workspaces    │  │ Chromium · noVNC               │
└────────────────┬─────────────────┘  └─────────────┬──────────────────┘
                 └─────────> egress proxy <─────────┘ ──> OpenAI API · web
```

| Component | Runs as | Responsibilities | Trust |
|---|---|---|---|
| **app** | `assistant serve` | API for the native apps, sync of living objects over WSS, device presence, Inspector queries, OAuth callbacks | Your session. Writes policies and grants only on your explicit action. |
| **worker** | `assistant worker` | Scheduler, router, prechecks, attention policy, context manifests, the **app-server client** (threads, turns, approvals), the **tool router** (answers Codex dynamic-tool calls by asking the broker), delivery router | Sees untrusted content. Holds no secrets. |
| **broker** | `assistant broker` | Connectors, token store, policy gate, operations and receipts, the assistant tools API, browser broker, push sender | Trusted. Holds every connector secret and the encryption key. |
| **agent** | `assistant-agent` image: pinned `codex`, runtimes, `sandboxd` | One `codex app-server` per host, spawned and bridged by `sandboxd`. `CODEX_HOME` (auth and thread rollouts) and workspaces live on its volumes. | Disposable. Holds the OpenAI credential, and no connector credentials. |
| **browser** | `assistant-browser` image: Chromium, Playwright, noVNC, `sandboxd` | Driven only by the broker through restricted commands | Disposable. No credentials. |
| **egress** | `assistant egress` | Allowlisting proxy, with one rule set per sandbox kind | The only way out for agent and browser hosts |
| **postgres** | `pgvector/pgvector` or external | Everything authoritative | Each service has its own role. The worker can't write policies, grants or credentials. |

## 4. Runtime: Codex app-server

All facts here come from the [App Server docs](https://developers.openai.com/codex/app-server). Pin the Codex version, and generate protocol types from that exact version with `codex app-server generate-ts` or `generate-json-schema`. The output is version-specific, so contract tests run in CI.

### Transport

- `sandboxd` in each agent host spawns `codex app-server` over **stdio**, the default and stable transport. It bridges that stdio to the worker over our own authenticated stream.
- We don't use the app-server's WebSocket listener. It is experimental, and it's unauthenticated by default on non-loopback addresses.
- The worker sends `initialize` with `clientInfo` (used in OpenAI's compliance logs), then `initialized`. It opts into `experimentalApi` only for dynamic tools.
- On overload (`-32001`), the worker retries with exponential backoff and jitter.

### Mapping our concepts onto app-server

| Ours | App-server |
|---|---|
| Channel conversation (`#main`, topics) | A long-lived thread per channel: `thread/start`, then `thread/resume`. Codex compaction handles growth, and the worker can trigger `thread/compact/start`. |
| Chat turn | `turn/start` with your message plus the context manifest block. A message you send mid-turn uses `turn/steer` (with `expectedTurnId`). Stop uses `turn/interrupt`. |
| Background attempt (research, brief, task) | A **fresh thread** with an explicit objective and selected context, as dots does for delegated tasks. It can be `thread/fork` (`ephemeral`) when it should start from a channel's conversation. It's archived or deleted once the result is stored. |
| Triage batch and post-run attention assessment | A turn with an `outputSchema`, which yields structured JSON. Triage threads run with no tools and are deleted after the result is stored. |
| Assistant tools (sources, memory, cards, operations, browser) | **Dynamic tools** declared on `thread/start`. Codex sends `item/tool/call` to the worker, which knows the thread, and so the attempt and its scope. The worker forwards the call to the broker, and the broker re-checks scope against the ledger. |
| Codex's own approvals | `item/commandExecution/requestApproval`, `item/fileChange/requestApproval` and `item/permissions/requestApproval` are answered by the worker's policy for that thread profile (below). They never reach you as raw prompts. |
| Questions to you | Never held open inside a turn. The dynamic tool `ask_user` or `propose_operation` returns *queued*, the turn ends, and the attempt parks. Your answer starts a new turn. A parked attempt holds no turn, worker or browser. |
| Streaming to the apps | `item/started`, `item/completed` (authoritative) and the deltas, forwarded as living-object updates |
| Usage and budgets | `thread/tokenUsage/updated` per thread, plus `account/rateLimits/read` and `account/rateLimits/updated` for ChatGPT sign-in |

**Dynamic tools are experimental.** If they change, the fallback is a broker-hosted MCP server, with one app-server process (and one token) per attempt. The cost of the fallback is per-process startup latency.

### Thread profiles

| Profile | Used by | `sandboxPolicy` | Command and file approvals | Tools |
|---|---|---|---|---|
| **assistant** | chat, briefs, research, consolidation | `readOnly`, with `readOnlyAccess` limited to the workspace | Auto-**decline** all commands and file changes | Dynamic assistant tools only. Codex's built-in web search is off; research uses broker web tools, which are logged and allowlisted. |
| **triage** | triage batches, attention assessments | `readOnly` | Decline everything | None. Structured output only. |
| **task** | coding and file work you start or approve | `workspaceWrite` with network through the egress proxy, or `externalSandbox` where the kernel can't run Codex's Linux sandbox (`doctor` checks which) | Auto-accept inside the workspace. Permission escalations become cards. | Dynamic assistant tools plus Codex built-ins |

Declining commands on assistant threads matters. A prompt-injected email can't make the model read `CODEX_HOME/auth.json` or anything else on the host.

### Sign-in

- **API key** (recommended, and the default for the always-on loop): put `OPENAI_API_KEY` in `agent.env`. The agent host stores it with `codex login --with-api-key` on first start. Use a dedicated OpenAI project with a hard budget.
- **ChatGPT sign-in** (optional, personal self-hosted installs only):
  - The app calls `account/login/start` with `chatgptDeviceCode` through the worker. The native app shows the URL and code, and Codex stores and refreshes the tokens in `CODEX_HOME`.
  - OpenAI's docs say app-server sign-in is fine to keep using in **local or open-source apps**, recommend migrating to *Sign in with ChatGPT*, and state it "has never been permitted for commercial or hosted services".
  - So it's never offered when you host the assistant for anyone else. Background work pauses before your plan's rate limits run out, keeping a reserve for interactive use.
- **The model credential lives on the agent host.** That's the one exception to "the broker holds every secret". Codex calls OpenAI itself.
  - Mitigations: a project-scoped key with a budget, no connector credentials on that host, the egress allowlist, and declined shell commands on assistant threads.
  - Hardening option for later: point Codex at a broker-side gateway (a custom provider `base_url`) so the agent host holds only a per-host token.

### Model choice

- Discover models with `model/list` and set `ASSISTANT_MODEL` (example: `gpt-6.3-astra`).
- Effort per run kind: low for triage, medium for chat and briefs, high for tasks. More reasoning goes into the attention decision than into discovery, following Duet's 10 Dec change.

## 5. The ledger

```
commitment   what the assistant is responsible for
             kind:   brief | routine | watch | follow_up | task | goal | reminder
             origin: default | user | inferred           owner: you | assistant
             state:  observing | watching | working | waiting(you|external|time)
                     | done | cancelled | failed
             objective, waiting_for, expected_by, next_check_at (agent-chosen, scheduler-bounded),
             latest_useful_at, deadline, stop_condition, escalation,
             channel, evidence[], risk_ceiling, allowance, coverage (sources + gaps)

routine      versioned "when + how": trigger (schedule rrule+tz | typed event filter | semantic filter),
             precheck, procedure (skill), destination, expiry, hourly cap
occurrence   one per scheduled instant / matching event revision / agent-chosen wake; unique → idempotent
attempt      one run: Codex thread id, profile, lease + generation, limits (wall-clock, turns, tokens),
             context manifest, structured assessment, outcome
operation    one outbound effect: operation_id, exact intent, status pending|sent|failed|unknown, receipt
approval     bound to intent hash + object revision + policy version + memory revisions; expires
item         anything shown to you: outcome, commitment, revision;
             delivered_at, seen_at (per device), acknowledged_at, resolved_at
```

Supporting tables:
- **Sources:** `events` (durable inbox), `source_cursors`, `grants` (source × scope × purpose).
- **Memory and context:** `facts` (§7), `context_manifests`, `skills`.
- **Conversation:** `channels`, `messages` (each referencing living objects), `devices` (presence).
- **Control:** `policies`, `budgets`, `changes` (every self-modification, with its reason and an undo), `forget_journal`.

## 6. Attention: wake → investigate → surface → deliver

| Stage | Question | Mechanism |
|---|---|---|
| **Wake** | Is there anything to check? | A source event, a schedule, a deadline crossing, or a wake the agent chose itself. Events cancel or advance pending timers. |
| **Investigate** | Is this worth spending inference on? | Grant check, dedupe, typed precheck (new item, changed field, state transition, deadline crossed), an optional cheap semantic filter (triage with `outputSchema`), and a baseline set when a watch is created |
| **Surface** | Does the result deserve your attention? | A structured post-run assessment, judged centrally by the primary assistant against commitments and preferences |
| **Deliver** | Is this the right moment and device? | Presence, conversation state, urgency, quiet hours and acknowledgments |

```
provider push / poll
└─> broker connector ─> inbox row (committed before ack) ─> cursor advances
    └─> worker router: grants · tier (direct | ambient | ignore) · routine matches · one owner claim
        └─> precheck (no model) ── nothing material ─> quiet result, logged
            └─> triage / routine attempt / research (Codex turns)
                └─> structured assessment ─> attention policy (primary assistant only)
                    └─> outcome: silent | record | update | brief | decision | interrupt
                        └─> delivery router: device · moment · deferral bound
```

**Post-run assessment.** Every background turn ends with an `outputSchema` covering:
- What changed, and why it matters to you.
- Whether you're likely already aware, and whether it's already resolved.
- Whether it needs a decision, and what happens if we wait.
- The latest useful intervention time, and the evidence (with source references).

**Outcomes:**

| Outcome | Example |
|---|---|
| **silent** | Nothing material, a duplicate, or something you already handled (you replied from Gmail, so the follow-up is cancelled) |
| **record** | Learned something useful for later (memory only) |
| **update** | Refresh an existing task, note or Page without a message (a colleague confirms an expected delivery) |
| **brief** | Relevant but can wait (a delivery date changes next month) |
| **decision** | A card that needs you, without a push yet |
| **interrupt** | Waiting would materially reduce your options (tomorrow's delivery changes and you need to act) |

**Delivery rules:**
- **The phone waits while you're on the Mac.** If you're active on the Mac, the iPhone stays quiet. An item that needs input escalates to the phone after about 3 minutes unless you open it first.
- **Interruptions wait for a natural pause in the conversation,** but never past `latest_useful_at` (bounded deferral).
- **Default limits:** 2 discretionary pushes per day, and quiet hours. Alarms you set yourself bypass both.
- **Seeing isn't resolving.** Seeing an item on one device stops duplicate pushes on the others, but the decision stays open until it's acknowledged or resolved.
- **Three workers hitting the same broken account** produce one reconnect request.
- **Background approvals expire** after 30 minutes by default. Approvals you start in chat don't expire by timer, but are always revalidated.

**Three kinds of wake work together:**
- **Event handlers** provide responsiveness.
- **Sweeps** (07:30 brief, plus conditional checks at 11:30 and 15:30) catch cross-source connections no single handler anticipates, such as a new email contradicting a project decision.
- **Agent-chosen wakes** provide follow-through.

**Limits** (Grok's published values as a starting point):
- Minimum schedule interval of 5 minutes, and 15 minutes for web pages.
- A cap on runs per routine per hour, plus an aggregate cap.
- 20 runs of history per routine.
- A routine that hits its rate limit fails visibly and doesn't retry automatically.
- Inferred polling routines move to event triggers once one becomes available.

**Learning without configuration** (unchanged from v2):
- Defaults are ordinary routines.
- Connecting an account shows one pre-filled receipt with a 24-hour window. The deep import is a one-tap card.
- Inferred routines start in observation mode. Silent ones auto-activate after a useful week; ones that would interrupt you need one tap.
- Cadence adapts only for inferred checks.
- Cards carry corrections: *Already handled · Wrong channel · Too noisy · Stop reading this*.
- Weekly calibration samples suppressed items.
- Preference notes capture subject, condition and delivery. Duet's example: "vendor updates can wait for the brief unless a price or date changes."

## 7. Memory and context

| Layer | Contents | Lifetime |
|---|---|---|
| **Core profile** | Identity, timezone, language, stable preferences, your instructions (protected) | Persistent |
| **Topic memory** | People, companies, projects, decisions, relationships | Versioned |
| **Channel context** | Channel notes, objectives, local preferences | Persistent in scope |
| **Commitment state** | Obligations, deadlines, dependencies, next checks | Until resolved |
| **Working memory** | Task progress, intermediate findings, hypotheses | Attempt lifetime |
| **Archive** | Original messages, documents, events, superseded facts | Retention policy |

**Fact properties:**
- **Bitemporal:** each fact records when it was true and when we learned it.
- **Lineage:** which source objects it came from.
- **Trust level:** something you stated outranks something the agent observed.
- **Disclosure scope:** knowing a fact is separate from being allowed to say it. A private reason can shape a public draft without appearing in it.

**Writes and consolidation:**
- Corrections apply **immediately**.
- Nightly consolidation only merges, links and archives. It never adds new facts.
- The agent works with memory through dynamic tools (`memory.search`, `memory.read`, `memory.write`) over a file-like view, with Markdown as a derived editing view.

**Context manifest for every run.** It records which memories went in (with their revisions), what was retrieved, why each item was included, and which audience may see the output. Outputs (drafts, cards, approvals) record the revisions they depend on.

**Corrections invalidate dependents.** Say you change "launch Friday" to "Monday" in `#personal`:
- The parked announcement draft and its approval are invalidated.
- The resumed attempt gets the correction.
- Customer drafts use Monday without mentioning the private reason.

**Context per run kind:**

| Run | Context |
|---|---|
| Chat | Relevant profile, channel history (the Codex thread), related facts and commitments |
| Triage | Event excerpt, matching rules, relevant deadlines, prior disposition |
| Brief | Unresolved commitments, recent changes, upcoming deadlines, what was already surfaced |
| Background task | Objective, evidence, constraints, permissions, previous progress, but **not** all history |
| Resumed task | Checkpoint, wake reason, corrections since parking, current dependency revisions |
| Voice (later) | Recent conversation, the selected task, minimal personal context (latency-sensitive) |

**Forget:**
- *Disconnect* stops reading a source.
- *Forget* deletes everything derived from it, including Codex thread rollouts that contain it (by archiving or deleting those threads).
- A `forget_journal` is replayed after any backup restore, so restoring a backup never brings forgotten data back.

## 8. Agent CLIs: v1 and later

v1 supports exactly one backend, **Codex through app-server**. The worker codes against an internal `AgentRuntime` interface:
- start or resume a session
- run a turn (input, context, output schema)
- stream items
- answer approvals and tool calls
- steer, interrupt
- report usage

A second adapter for the **Agent Client Protocol (ACP)** would cover most other CLIs for *delegated tasks*. They'd get tools through a broker MCP server passed in per session, and they wouldn't run the always-on loop.

| | **Codex** (v1) | **Antigravity** `agy` | **Muse Code** `muse` | **Grok Build** `grok` | **Claude Code** |
|---|---|---|---|---|---|
| Integration surface | app-server JSON-RPC: threads, turns, approvals, dynamic tools, `outputSchema` | `agy -p` with `--input-format`/`--output-format stream-json`, `--json-schema`; ACP; SDK | `muse exec` (`--json`, `--max-model-steps`, `--session-id`); `muse serve` session protocol + TS SDK; ACP via third-party adapters | `grok -p --output-format streaming-json`, `--json-schema`, `--max-turns`; ACP via `grok agent stdio` | `claude -p` stream-json; ACP via adapter |
| Automation sign-in | API key (recommended) or ChatGPT sign-in through app-server | Cached Google sign-in, or a Gemini API key, which Google's FAQ points third-party agents to | `META_API_KEY`, which Meta's docs say to use for pipelines; browser sign-in otherwise | `XAI_API_KEY` for CI, or `grok login --device-auth` | API key, or the user's own sign-in through Anthropic's flow |
| License | Apache-2.0 | Proprietary | Closed source | Apache-2.0 (first-party code) | Proprietary |
| Terms relevant to us | App-server sign-in is OK for local/OSS apps and never for commercial or hosted services | The 1 Dec 2026 ToS allows calling the **unmodified** harness headless, as a subagent or via ACP. It forbids using its credentials outside the runtime, raw-model-proxy use, and sharing entitlements. A Google forum answer says an outer harness that injects its own system instructions or automated loops isn't permitted on personal sign-in, so use an API key | No published terms on third-party use found, so API key only | No published terms found, so API key only | Unmodified binary, official sign-in, own credentials, ordinary individual use |
| Gotchas | Dynamic tools and the WebSocket transport are experimental. Schemas are version-specific. | A soft-denied approval exits `0` with an empty response, so check `status` and the response, not the exit code | An exit code of 0 means the turn ended, not that the work is right | Old versions hung after `-p` (fixed in 1.0.67). Pin and disable auto-update. | — |
| Fit | **Core runtime** | ACP adapter for delegated coding/research | ACP or session-protocol adapter | ACP adapter | ACP adapter |

**Rule for every non-OpenAI CLI: use API keys in automation.** Subscription sign-ins are for your own interactive use, if at all, because our assistant *is* an outer harness that injects context and runs loops.

## 9. Approvals and side effects

Unchanged from v2, with two additions: approvals bind to **memory revisions**, and background approvals expire.

1. **Record the intent first.** The operation row (account, operation, recipients, content hash, attachments, amount, object revision) is written before anything is sent.
2. **Bind the approval.** It covers the intent hash, policy version, memory revisions and an expiry.
3. **Revalidate** on resume and again right before dispatch. Two clicks still produce one dispatch.
4. **Dispatch idempotently.** Emails carry our own `Message-ID`. A crash between sending and storing the receipt marks the operation `unknown`, which is reconciled against the provider, or asked about if that's inconclusive.
5. **Review in three layers:**
   - The deterministic gate is authoritative.
   - A model-based action reviewer can only tighten decisions.
   - An outgoing-information check enforces disclosure scopes.
6. **Approvals are always native, fixed views,** never agent-generated UI.
7. **Pause and stop reading.** *Pause all* stops dispatch, child attempts, reminders and pending writes, and shows what's in flight. *Stop reading* is per source.

## 10. Native apps (SwiftUI, iPhone and Mac)

**Three rendering layers:**

| Layer | Technology | Used for |
|---|---|---|
| Native shell | SwiftUI (AppKit/UIKit where needed), Swift Charts | Chat, channels, Activity, approvals, settings, Inspector |
| Dynamic native UI | Server-sent component JSON rendered by a SwiftUI component registry | Briefs, Pages and dashboards, comparisons, itineraries, forms |
| Web content | Isolated `WKWebView` | noVNC takeover |

- **Messages reference living objects.** An approval, task, draft, Page or browser session has its own ID and lifecycle in Postgres, and chat messages point at it.
  - Approve on the iPhone, and the Mac updates instantly.
  - A Page refreshes without a new message.
  - A stale approval becomes visibly invalid.
- **Candidates for the dynamic UI layer:** [json-render for SwiftUI](https://github.com/vercel-labs/json-render/blob/main/swift/JSONRender/README.md) (Apache-2.0, streaming patches; validation rules are decoded but not enforced) and [A2UI](https://github.com/a2ui-project/a2ui) with a [community Swift renderer](https://github.com/BBC6BAE9/a2ui-swift). Evaluate both before designing our own component protocol. The agent picks components and fills them with data. SwiftUI owns layout, accessibility and interaction.
- **Pages** (Grok-style) are persistent, agent-maintained dashboards in a Library. They refresh on open or on schedule, and their buttons run routines or operations through the gate. You can comment on a single chart to change just that chart.
- **Layout:**
  - iPhone: a list of chats that opens into the conversation. For You, Tasks, Activity and Artifacts share one sheet, and approvals are decided in For You or in the chat.
  - Mac: a sidebar of chats, the conversation in the center, and one open item beside it.
  - Later: widgets, Live Activities, Siri and Shortcuts, and a Mac menu-bar item.
- **Local store and offline:** the apps keep a local store of living objects, catch up from a sync cursor over WSS, and report presence (which device is active and which object is focused).
- **Inspector**, as native views:
  - Activity (first), Timeline, Routines (with Run now and Test), Goals, Schedule, Memory, Runs, Sources, Policies, Budgets and Agent (Codex sign-in status, rate limits, version).
  - Every draft, card and notification opens its **context manifest**: "Why did you think this was relevant? Where did you learn that? What changes if I correct it?"
- **Push:**
  - An App Store build can only be pushed with the publisher's APNs key, so self-hosted servers send a content-free wake through a **push relay** the project runs.
  - A Notification Service Extension then fetches and decrypts the content from your own server over Tailscale.
  - If you build the app yourself, the server can talk to APNs directly with your own key (`ASSISTANT_PUSH_MODE=apns`).

## 11. Configuration

**Env files**, so each secret reaches only the process that needs it:
- `.env` holds non-secret config for every service.
- `secrets.env` is read only by the **broker**.
- `agent.env` is read only by **agent hosts**.

**Rules:**
- Every secret also accepts `<NAME>_FILE`.
- Internal secrets are generated on first boot.
- `ASSISTANT_DEFAULT_*` seeds behavior once; after that, behavior lives in the database.
- One schema in code generates `.env.example`, `secrets.env.example`, `agent.env.example`, the Helm `values.schema.json` and this table.

| Variable | File | Default | Purpose |
|---|---|---|---|
| `ASSISTANT_VERSION` | .env | — | Image tag (Compose). Pin it. |
| `ASSISTANT_PUBLIC_URL` | .env | **required** | Where the apps reach the server. Also used for OAuth callbacks. |
| `ASSISTANT_DATABASE_URL` | .env | bundled Postgres | External Postgres 16+ with pgvector |
| `TZ` | .env | `UTC` | Default timezone for check times |
| `ASSISTANT_AUTH` | .env | `passkey` | `passkey`, `oidc` (+ `ASSISTANT_OIDC_*`) or `proxy` (trusted identity headers) |
| `ASSISTANT_CODEX_VERSION` | .env | pinned per release | Codex in agent hosts. Auto-update off. Protocol types are generated from this version. |
| `ASSISTANT_CODEX_AUTH` | .env | `api-key` | `api-key` or `chatgpt` (personal self-hosted installs only, §4) |
| `ASSISTANT_MODEL` / `ASSISTANT_MODEL_TRIAGE` | .env | server default from `model/list` | Main model and triage model |
| `ASSISTANT_EFFORT_TRIAGE` / `ASSISTANT_EFFORT_CHAT` / `ASSISTANT_EFFORT_TASK` | .env | `low` / `medium` / `high` | Reasoning effort per run kind |
| `ASSISTANT_CODEX_SANDBOX` | .env | `auto` | `auto`, `workspaceWrite` or `externalSandbox` for task threads |
| `ASSISTANT_BUDGET_DAILY_USD` | .env | `10` | API-key mode: hard ceiling, using `thread/tokenUsage` and a price table |
| `ASSISTANT_BUDGET_BACKGROUND_PCT` | .env | `60` | Share of the budget (or of ChatGPT rate limits) background work may use |
| `ASSISTANT_GMAIL_MODE` | .env | `poll` | `poll` or `pubsub` (+ `GOOGLE_PUBSUB_SUBSCRIPTION`) |
| `ASSISTANT_AGENT_HOSTS` / `ASSISTANT_BROWSER_POOL` | .env | `1` / `1` | Number of agent hosts and browser sandboxes |
| `ASSISTANT_EGRESS_ALLOW` | .env | — | Extra hosts task threads may reach |
| `ASSISTANT_PUSH_MODE` | .env | `relay` | `relay`, `apns` (your own app build) or `none` |
| `ASSISTANT_PUSH_RELAY_URL` | .env | project relay | Payloads are content-free |
| `ASSISTANT_DEFAULT_BRIEF_TIME` / `ASSISTANT_DEFAULT_QUIET_HOURS` | .env | `07:30` / `21:00-07:30` | First-boot seeds |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `ASSISTANT_LOG_LEVEL` | .env | — / `info` | Observability |
| `OPENAI_API_KEY` | agent.env | — | Stored into `CODEX_HOME` on first start. Use a dedicated project with a budget. |
| `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` | secrets.env | — | Your Google OAuth client. Set it to *In production* or *Internal*; Testing mode expires tokens after 7 days. |
| Apps at Google and Slack, Apple keys, models, calls, push and the quick check | **Settings → Server** in the web app | — | Each service keeps its own in a private volume. See [decision 24](docs/decisions/24-settings-on-the-web.md). |
| `APNS_KEY_FILE` / `APNS_KEY_ID` / `APNS_TEAM_ID` / `APNS_TOPIC` | secrets.env | — | Only with `ASSISTANT_PUSH_MODE=apns` |
| `ASSISTANT_SECRET_KEY` | secrets.env | generated into the `secrets` volume | Encrypts tokens at rest. **Back it up.** |

## 12. Deployment

**Images:**
- `assistant`: one binary with the commands `serve`, `worker`, `broker`, `egress`, `migrate`, `doctor`, `backup` and `restore`.
- `assistant-agent`: pinned Codex, git, node, python and `sandboxd`.
- `assistant-browser`: Chromium, Playwright, noVNC and `sandboxd`.

**Network exposure:** no inbound internet access is needed. Reach the server over Tailscale or your own ingress.

### Docker Compose

```bash
curl -fsSLO https://…/compose.yaml
for f in .env secrets.env agent.env; do curl -fsSL "https://…/$f.example" -o "$f"; done
# .env: ASSISTANT_PUBLIC_URL, ASSISTANT_VERSION   agent.env: OPENAI_API_KEY (or use ChatGPT sign-in in the app)
docker compose up -d
docker compose run --rm app doctor
```

```yaml
# compose.yaml (sketch)
name: assistant

x-assistant: &assistant
  image: ghcr.io/OWNER/assistant:${ASSISTANT_VERSION:?set ASSISTANT_VERSION in .env}
  env_file: .env
  restart: unless-stopped

services:
  postgres:
    image: pgvector/pgvector:pg17
    environment:
      POSTGRES_USER: assistant
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:-change-me}
      POSTGRES_DB: assistant
    volumes: [pgdata:/var/lib/postgresql/data]
    healthcheck: { test: ["CMD", "pg_isready", "-U", "assistant"], interval: 5s }
    restart: unless-stopped

  migrate:                     # schema + per-service roles, then exits
    <<: *assistant
    command: ["migrate"]
    restart: "no"
    depends_on: { postgres: { condition: service_healthy } }

  app:
    <<: *assistant
    command: ["serve"]
    ports: ["127.0.0.1:8080:8080"]
    depends_on: { migrate: { condition: service_completed_successfully } }

  worker:                      # app-server client; reaches agent hosts via sandboxd
    <<: *assistant
    command: ["worker"]
    networks: [default, agent]
    depends_on: { migrate: { condition: service_completed_successfully } }

  broker:                      # the only service with secrets.env and the encryption key
    <<: *assistant
    command: ["broker"]
    env_file: [.env, secrets.env]
    volumes: [secrets:/data/secrets, backups:/data/backups]
    networks: [default, browser]
    depends_on: { migrate: { condition: service_completed_successfully } }

  egress:                      # :3128 browser rules, :3129 agent rules
    <<: *assistant
    command: ["egress"]
    networks: [default, agent, browser]

  agent:                       # one codex app-server per host
    image: ghcr.io/OWNER/assistant-agent:${ASSISTANT_VERSION}
    env_file: [{ path: agent.env, required: false }]
    environment:
      CODEX_HOME: /codex
      HTTPS_PROXY: http://egress:3129
    volumes: [codex-home:/codex, workspaces:/workspaces]
    networks: [agent]

  browser:
    image: ghcr.io/OWNER/assistant-browser:${ASSISTANT_VERSION}
    environment:
      HTTPS_PROXY: http://egress:3128
    shm_size: 1gb
    deploy:
      replicas: ${ASSISTANT_BROWSER_POOL:-1}
    networks: [browser]

networks:
  agent:   { internal: true }  # no direct internet; only via egress
  browser: { internal: true }

volumes: { pgdata: {}, secrets: {}, backups: {}, codex-home: {}, workspaces: {} }
```

**One agent host by default.** One app-server serves many concurrent threads. Scaling out needs one `CODEX_HOME` per host, with thread affinity recorded in Postgres. That's natural in Helm, where each StatefulSet pod gets its own volume. In Compose, add more `agent-N` services.

### Helm

```bash
kubectl create namespace assistant
kubectl -n assistant create secret generic assistant-secrets --from-env-file=secrets.env
kubectl -n assistant create secret generic assistant-agent --from-env-file=agent.env
helm install assistant oci://ghcr.io/OWNER/charts/assistant -n assistant -f values.yaml
kubectl -n assistant exec deploy/assistant-app -- assistant doctor
```

```yaml
# values.yaml (sketch). `config` takes exactly the keys from .env
config:
  ASSISTANT_PUBLIC_URL: https://assistant.example.com
  TZ: UTC
existingSecret: assistant-secrets       # broker only

postgres:
  bundled: true                         # single-replica StatefulSet, pgvector image
  externalUrlSecret: ""                 # or bring your own (e.g. CloudNativePG)

agent:
  replicas: 1                           # StatefulSet; each pod has its own CODEX_HOME PVC
  codexVersion: ""                      # pinned per release
  auth: api-key                         # api-key | chatgpt (personal installs only)
  existingSecret: assistant-agent       # OPENAI_API_KEY, agent pods only
  sandbox: auto                         # auto | workspaceWrite | externalSandbox
  codexHomeSize: 5Gi

browser:
  driver: kubernetes                    # one Pod per attempt
  runtimeClassName: ""                  # e.g. gvisor

networkPolicy: true                     # agent/browser pods reach only egress (+ broker/worker as needed)

push:
  mode: relay                           # relay | apns | none

expose:
  ingress:   { enabled: false, className: "", host: "" }
  tailscale: { enabled: false }         # via the Tailscale Kubernetes operator

backup: { schedule: "0 3 * * *", pvcSize: 10Gi }
```

**Upgrades and backups** work as in v2:
- `migrate` runs first (a hook Job in Helm).
- `assistant backup` takes a `pg_dump` plus the `secrets` volume. `CODEX_HOME` doesn't need backing up, because threads are rebuilt from Postgres. Re-sign-in may be needed in ChatGPT mode.
- The forget journal is replayed on restore.
- CI runs a Compose smoke test and a kind-cluster Helm install, then `doctor` and the app-server contract tests.

## 13. Build order

1. **Server core and observation.**
   - Ledger, ingestion (Gmail, Calendar, Slack) with cursors and repair, and prechecks.
   - The agent host and app-server client: triage and post-run assessment via `outputSchema`, and a read-only morning brief.
   - Compose, Helm and `doctor` from day one.
   - Replay a week of your data in shadow mode without sending anything.
2. **Native apps v0.** Chat in `#main`, Activity and Timeline, living-object sync, push through the relay, and Codex sign-in (device code).
3. **Channels and memory.** Six layers, context manifests, dependency invalidation and the forget journal.
4. **Attention and delivery.** Agent-chosen wakes, the six outcomes, presence-aware routing, bounded deferral, corrections on cards, and budgets and rate-limit reserves.
5. **Bounded execution.** Broker operations, exact approvals, task threads, browser sandboxes with takeover.
6. **Learning.** Observation mode for inferred routines, proposals, adaptive cadence, nightly consolidation, weekly calibration.
7. **Dynamic UI.** The component registry (json-render or A2UI), Pages and the Library.
8. **More backends and voice.** ACP adapter (Antigravity, Grok Build, Muse Code, Claude Code) for delegated tasks, then LiveKit voice.

Study before building steps 1–4: OpenDuet (memory revisions, conformance suite, attention service), OpenMausBot (prechecks, notification policy), Hermes (delivery recovery) and Rakazo (transactional wake). Learn from them rather than depending on them.

## 14. Open decisions

- **Project name:** env prefix, images, chart and bundle IDs.
- **Server language.** TypeScript gets app-server types directly from `generate-ts`. Go or Rust would generate from the JSON Schema; a Rust crate, `codex-codes`, exists.
- **Push relay:** who operates it, its privacy policy, and whether the app ships on the App Store or TestFlight, or you build it yourself.
- **Retention** for derived data and backups.
- **Sign in with ChatGPT.** Whether to apply for OpenAI's partner programme if the project ever becomes a hosted service, since app-server sign-in would no longer be allowed there.
- **Which providers give reliable receipts.** That decides where you must press the final button yourself.

## Sources

- **Research:**
  - Project research report, `proactive-assistants.md` (external)
  - Dots: [tasks and memory](https://learn.chatgpt.com/docs/dots/tasks-and-memory)
  - Duet: [10 Dec update](https://claude.com/resources/articles/claude-duet-waitlist-lifted)
  - Muse: [how we designed Muse](https://muse.ai/blog/how-we-designed-muse) and [safety architecture](https://muse.ai/blog/security-and-safety-for-ai-agents-our-approach-with-muse)
  - Grok: [routine triggers](https://docs.grok.com/grok-bot/routine-triggers), [notifications](https://docs.grok.com/grok-bot/settings-and-notifications) and [Pages](https://docs.grok.com/grok-bot/pages)
  - OpenDuet: [memory](https://github.com/ychampion/openduet/blob/main/docs/MEMORY.md)
  - OpenMausBot: [notification policy](https://github.com/milind-soni/OpenMausBot/blob/main/docs/notification-and-proactivity-qa.md)
  - [Bounded deferral (Microsoft Research)](https://www.microsoft.com/en-us/research/publication/principles-of-bounded-deferral-for-balancing-information-awareness-with-interruption/)
- **Codex:** [App Server](https://developers.openai.com/codex/app-server), [authentication](https://learn.chatgpt.com/docs/auth)
- **Other CLIs:**
  - [Antigravity headless](https://antigravity.google/docs/cli/headless/) and [1 Dec terms coverage](https://news.sulat.com/2026/12/01/antigravity-terms-update/)
  - [Muse Code docs](https://dev.meta.ai/docs/muse-code) and [auth](https://dev.meta.ai/docs/muse-code/auth)
  - [Grok Build docs](https://docs.grok.com/build/overview) and [repo](https://github.com/xai-org/grok-build)
  - [Claude Code legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)
- **Provider contracts:**
  - [Gmail push](https://developers.google.com/workspace/gmail/api/guides/push) and [sync](https://developers.google.com/workspace/gmail/api/guides/sync)
  - [Calendar sync](https://developers.google.com/workspace/calendar/api/guides/sync)
  - [Slack Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/)
