# How a wake reaches Pip

Waddleby runs seven logical roles on the existing worker and agent processes. The apps describe each one by its work. The short names below are internal and only appear in settings, logs, metrics, the database and code. No extra containers or model accounts are required. The worker owns database transactions. The agent starts a fresh model session for each attempt. Pip is the only identity the owner talks to.

## Role selection

| Work and internal name | Wakes for | Preferred model | Access |
| --- | --- | --- | --- |
| Main Chat (`pip`) | Direct Main Chat input and inline replies | GPT-6.3 Astra, low | Main Chat history, active workspace summaries, global memory and owner tools |
| Calls (`pip` or `robin`) | A request spoken in a call | GPT-6.2 Sol, medium, Priority | As above, with the last minutes of the call. A call from a topic also reads recent Main Chat messages. |
| Topics and follow-ups (`robin`) | A topic conversation, an ordinary scheduled follow-up or a short project review | GPT-6.2 Sol, low | That conversation, its scoped tools, global and local memory. Scheduled follow-ups have no actions. |
| Sorting updates (`wren`) | A routine group that survived connector filtering | GPT-6.2 Sol, medium | Event metadata, delivery preferences, global communication preferences for the wording, topic goals and opt-in worker routing labels |
| Research and checks (`kite`) | Investigations, critical events, private assignments, research and tasks | GPT-6.3 Astra, medium | The specific capability of the job. Public research has web search and no saved memory. An investigation can search its local evidence. |
| Memory (`owl`) | Eligible idle owner statements and topic closure | GPT-6.3 Astra, low | Selected statements, candidate refs and scoped duplicate checks |
| Briefs (`lark`) | Day context, daily briefs and Google meeting preparation | GPT-6.3 Astra, medium | Current agenda items, selected evidence, global agenda and delivery preferences, and in briefs the global communication preferences |
| Browser (`jay`) | A job for the optional [shared browser](browser.md) | GPT-6.2 Sol, medium | That job and the pages of its own signed-out window. No history, notes, accounts or web search. |

The agent sends the configured model and reasoning level as they are. A model the plan lacks fails the turn. Only calls and [quick web questions](#configuration), which have no setting, and topics without a model of your own fall back to another one. To see which models your settings use and which of them the plan has, run [`waddleby plan check`](plan.md#connect) or open **Settings → Account → ChatGPT**. There is no speculative retry at another price. If the provider refuses a request from a call within ten seconds because it is overloaded, before any work, the worker sends it once more after a second or two. It doesn’t if the provider asks for a longer wait. A lost connection is never repeated, because the provider may have worked on it. The voice then says that the request failed and offers to try again.

To choose a model for a role, see [Configuration](#configuration). Rebuild the worker, agent, API and enabled connectors together during the [081 upgrade](README.md#upgrading-to-081). The selector is in [inference/roles.go](../inference/roles.go). A role name grants no permissions.

### Work with its own model

Some work differs from the ordinary turns of its role and was compared on its own. Go recognizes it from the job, never from the text.

| Work | Runs with |
| --- | --- |
| A request spoken in a call | Always GPT-6.2 Sol, medium. Settings for Main Chat (`PIP`) and topics (`ROBIN`) don’t apply. On a plan without Sol it uses GPT-6.3 Astra, high. The agent then tries Sol again after an hour. |
| Notes from a meeting file in a chat | Always GPT-6.3 Astra, high |
| Combining the results of several searches | The `KITE_COMPLEX` settings. Without any, the model of research and checks (`KITE`) with high effort |
| An investigation with contradictory evidence | The `KITE_COMPLEX` settings. If neither they nor the `KITE` settings are set, GPT-6.3 Astra, low. With only `KITE` set, its model with high effort. The sorting step has to flag the contradiction, and at least two more observations must be in scope. Go keeps it apart from routine events. |
| A project review with more than 4 KB of project data | GPT-6.3 Astra, high, whatever topics use by default. A model you set for topics (`ROBIN`) applies here too, and so does an effort other than `medium`. |

## Turn startup

Turns share no conversation state with the provider. Each one sends its complete input. Its own tool calls continue over the same connection. The agent keeps up to eight idle connections for 50 seconds and reuses one only for the same role. A turn after a longer pause opens a new connection. GPT-6.3 Astra then still finds its [prompt cache](plan.md#prompt-cache) for some minutes.

## Likely tools

A workspace with every connector has about 180 tools. A chat, topic or call gets the likely ones with their definitions, so that most requests need no step to find a tool. All others are found with `list_mcp_tools` and `inspect_mcp_tool` as before.

- **Core:** the first 25 tools of a fixed order in [chat/offers.go](../chat/offers.go) that the owner has connected and permitted, up to 18 KB. The order starts with mail, calendar, home and contacts and then has the usual first question to every other service. Chats, topics and calls share it. From 15 tools on, orders of their own covered no more of 687 recorded test requests.
- **Recent:** up to six more, up to 8 KB, that this conversation used in the last 14 days. Erased messages and everything before the conversation was cleared don’t count. A tool of a custom server counts only for that server. A topic with a confirmed work or open source area starts with a few of that area.
- **Long definitions:** some providers define tools of several kilobytes, such as Linear and Notion. The gateway shortens the explanations and, if that is not enough, keeps only names, types and choices. The list marks these tools as shortened, and the model can inspect them. A tool that is still over 2.5 KB takes no place in the list.
- **Permissions:** the gateway builds the list from the current permissions and checks each call again. A blocked tool is never listed. A side question sees only reads set to Always allow.
- **Prompt cache:** the list stands between the instructions and the conversation. It changes with a connection, the name or area of an account, a permission, a provider’s definition or a tool used for the first time. The next request then misses the cache from there on, about 3,000 tokens and the conversation.
- **Failure:** without a list the turn finds its tools as before.

Measured on 29 December 2026 with 15 invented requests, nine of them for rarer services, in a workspace with every connector (Astra low, standard tier, one run each):

| Tools in the prompt | 0 | 8 | 15 | 25 | all |
| --- | --- | --- | --- | --- | --- |
| Turns with connected tools that needed no search, of 14 | 0 | 5 | 8 | 13 | 14 |
| Model requests per turn | 4.9 | 3.8 | 3.4 | 2.7 | 2.7 |
| Seconds | 12.4 | 9.5 | 8.7 | 7.4 | 7.3 |
| Input of the first request, tokens | 7,056 | 7,955 | 8,795 | 9,765 | 23,750 |
| Credits per turn | 1.08 | 0.91 | 0.95 | 0.70 | 1.16 |

Calculated from these tokens for Priority and the live share of 77% uncached first requests, a turn costs about 4.1 credits with no tool in the prompt, 3.9 with 8, 15 or 25 and 8.7 with all. So 25 cost no more than fewer.

These requests used short invented definitions for Linear and Notion. With the providers’ real definitions, 25 tools of a workspace with every connector take 17 KB, about 1,000 tokens more than in the table. Counted offline, 1,024 of 1,084 earlier recorded test requests for connected tools (94%) then find every tool they called in the list.

`waddleby_connected_tools_total` shows whether the order fits real use. Many `searched` calls of one service mean that it needs another tool there.

## Related reads

An interactive conversation or a read-only investigation can use one bounded script for a chain of local lookups or multiple result pages. Single lookups stay direct. Every call still passes through the same scoped Go handler and counts toward the existing tool limit. Pip should return the useful evidence, stop at ambiguity or a repeated reference, and propose changes separately. A script cannot approve an action.

The local Code Mode flag alone does not determine whether a model uses scripts. A model may select its own tool mode. The agent continues to use the installed function host and the same registered tools.

## Reads at the same time

When the model asks for several reads of connected apps or several quick web questions in one step, they run at the same time: up to four reads of connected apps, and up to three on one account. The gateway decides what a read is. Only a known read set to Always allow runs ahead. Everything else, such as a tool that needs approval, keeps its place in the order and runs alone. A saved plan always runs its steps one after the other.

If the owner writes something in the meantime, the reads of that step still finish, but no request for approval leaves until the model has read the message.

## Configuration

Use **Models → Advanced** in the generator to change individual roles. Recommended is the default. Lightweight runs every role on Sol and disables escalation. Thorough raises reasoning for topic coordination, research and briefs. Choosing a preset resets custom role overrides. The preview and review step show the settings before download.

The agent accepts the same settings through its Compose environment, Viper file or CLI. A flag wins over its environment variable, then the file and then the built-in value. For example, these entries in the backend’s `.env` override two settings.

```dotenv
WADDLEBY_MODELS_ROBIN_EFFORT=high
WADDLEBY_MODELS_KITE_COMPLEX_EFFORT=off
```

Use `WADDLEBY_MODELS_<ROLE>_<SETTING>` with `PIP`, `ROBIN`, `WREN`, `KITE`, `KITE_COMPLEX`, `OWL`, `LARK` or `JAY`. For standalone commands the corresponding names are `--models.wren.model`, `--models.robin.effort` and `--models.kite-complex.effort`. The config file uses the same hierarchy.

A [quick web question](chat.md#private-text-in-a-search) always uses GPT-6.1 Terra with low effort. If the plan does not offer the model, the lookup uses the model of the turn. In December 2026 Terra and GPT-6 Luna both took about 5 seconds for 24 questions, and Astra took about 7 for 6. Luna answered some English questions in German or French and missed a price that Terra found.

| Setting | Values |
| --- | --- |
| MODEL | An account model ID, `default` for the provider default, or `auto` for the recommended model |
| EFFORT | `auto`, `default` or a level the model has. Use `off` on `KITE_COMPLEX` to keep all ordinary `KITE` settings. |

[OpenAI’s model pages](https://developers.openai.com/api/docs/models) list `low`, `medium`, `high`, `xhigh` and `max` for GPT-6.3 Astra and GPT-6.2 Sol, and also `none` for GPT-6.1 Terra and GPT-6 Luna (checked on 29 December 2026). The agent refuses to start with any other level for a model it knows. For a model it doesn’t know it also accepts `minimal`, `ultra` and `persistent`, and the provider decides.

An unset `KITE_COMPLEX` model is the one of `KITE`. `KITE_COMPLEX` covers contradictory evidence and combined research together. Every turn that someone waits for asks the plan for its [priority tier](plan.md#connect): chats, topics, calls and the quick web questions they ask. Tasks, scheduled checks, research nobody waits for on the phone and all other background work never do. The reply after an approval does, because the owner has just answered. If the provider refuses the tier before any work, the agent asks once more without it. Use Activity to see what each turn used. Recreate the agent after changing a direct Compose environment setting. Generated bundles contain fixed selections, so regenerate the file when changing them.

The optional screening service has its [own configuration](connectors.md#optional-decisions-service). Local rules remain the default.

## Skills

Direct conversations use [Pip’s base prompt](../inference/prompts/chat-base.md) with no host workspace. Investigations, private jobs and project reviews have a [read-only base](../inference/prompts/analysis-base.md) and keep their own task and output contracts. Routing, public research, callbacks and other scheduled work stay separate. Trusted instructions never include owner content.

The provider receives the tools allowed for each turn. Common actions and the approval boundary are described up front. The provider can load the other definitions when needed. The same server checks still apply to every call, including authorization, current evidence and exact approval of external changes.

Write each procedure for one outcome. Say when it applies and when to skip it. Describe the input, the steps that need judgment and the expected result. Keep examples short. Let the tool schema define accepted fields. Test the intended request alongside a similar request that should skip the guide. See [OpenAI's skill guidance](https://learn.chatgpt.com/docs/build-skills#best-practices) and [evaluation examples](https://developers.openai.com/blog/eval-skills/).

Role instructions and output formats are bundled in [prompts](../inference/prompts/) and [roles.md](../inference/skills/roles.md). Main Chat and topics share Pip’s instructions there. A short extra part says what each of them is for and that a topic cannot see other conversations. Calls, side questions and turns about a file get only that extra part. Go decides access from the conversation, never from the role. The agent also ships with [workflow guides](../inference/skills/). Chat and task turns see an index of eligible guides and can read one through `read_skill`. New files and tool-free project reviews get their specific procedure directly. A callback, a public researcher, a private assignment or a connector assessment cannot open this index.

For a repeated multi-step request, the agent can cite a previous owner instruction and offer `propose_skill`. The worker rechecks a completed, visible precedent in the same conversation. A suggestion starts inactive. For You lets the owner edit and enable it, rate it, pause it or delete it. Pausing withdraws the guide from discovery. Ratings refer to the current revision and negative feedback pauses the procedure. Up to twelve procedures per conversation and one outstanding suggestion keep the index compact. Approved personal guides are separate from memory notes and operator files. Delete them explicitly when no longer wanted.

Only eligible direct requests can retrieve the text with `read_skill`. Revision checks reject results after a concurrent withdrawal. Neither skill text nor a rating changes the tool allowlist. A synthetic positive case, opt-out and untrusted procedure example are in [the evaluation guide](../evals/README.md).

An external MCP catalog starts with configured names alone. `inspect_read` opens the selected provider for that turn and checks its read-only declaration. `run_read` requires the inspected name. A failed discovery leaves that operation unavailable. Treat an operator’s allowlist as a trust decision. Use only providers you trust to honor the declared read scope. No external write is available through this path.

For a local procedure, create `skills/exhibition/SKILL.md` in the backend directory. The included Compose service mounts `./skills` read-only. A standalone agent uses `--skills-dir` or `WADDLEBY_SKILLS_DIR`. Here is an example file.

```markdown
---
name: exhibition
description: Check an exhibition handover for access conflicts. Skip tentative bookings.
roles: [pip, robin]
---
# Plan an exhibition

Compare confirmed venue access with delivery and installation times.
Check that the bookings need the same crew or space. If they overlap,
report the affected time window and ask which booking can move.
```

Choose a lower-case folder name starting with a letter, up to 48 letters, digits or hyphens. Match its name in the header. Keep the description on one line up to 192 bytes, each file within 12 KiB and the combined index within 4 KiB. The default `roles` are `pip` and `robin`, for Main Chat and topics. Add `kite` for eligible topic tasks. Matching a bundled name replaces its procedure for the same role list. Changes apply on the next eligible turn. Active turns keep their original copy. Invalid configuration stops startup. An invalid later edit produces a warning and falls back to the bundled set for that turn.

Treat this directory like application code. Only the operator should write it. A guide can be sent to the provider. Keep credentials, owner history and private examples out. Only Markdown procedures are loaded. Uploads cannot install them, and they cannot add an action, grant access or approve a write. Try `go run ./cmd/waddleby eval --skills-dir ./skills` before updating an installation. See [the evaluator](../evals/README.md) for live comparisons.

## Project evidence

The [document procedure](../inference/skills/document-processing/SKILL.md) is supplied with a new attachment. A topic conversation can read it on demand. The model compares related events and the owner's intent. A room held for an early arrival can be perfectly consistent with a flight landing the following day. A check-in cutoff that expires before arrival may require a decision. The model can add a question to the record. A date conflict on the same reference, arithmetic error or stale revision still has independent checks in Go.

The model reads the content and names the kind of record. A warranty, ticket and conference registration can all supply typed dates and facts without dedicated parsers. The speaker can nominate a project, an earlier version, an estimated cost, a task and an expected outcome. `inspect_records` reads a bounded, topic-only snapshot over the existing NATS request channel. It searches up to 100 current entries, six per page. It omits original quotes, old versions and other conversations. A miss does not establish absence.

`capture_record` supplies verbatim excerpts, optional reference, state, cumulative amounts, milestones, deadlines and additional labeled facts. Quotes must come from this attachment or the last accepted owner input. Go resolves the page numbers, checks the typed values against the excerpts, compares versions, calculates costs and owns the transaction. Waddleby keeps unclear or partially read changes pending. Semantic interpretation can still be wrong. Review the original and use Undo or submit corrected evidence.

Uploads receive a local subset of tools. The runtime skips MCP discovery, account lookups, public research and notebook access for these file turns. The only automatic public price check reuses a matching, previously delivered project search. The server rechecks its topic and revision. No query text comes from the attachment. Each external write still requires its own exact owner confirmation.

## A routine update

1. The connector normalizes, filters and groups observations. JetStream buffers eligible events. PostgreSQL records intake before acknowledgement. Existing watches and deterministic checks remain available.
2. With connector investigations enabled, Wren sees a small batch. It can suppress noise, retain short-lived evidence, forward context, request an investigation or propose delivery. It cannot call owner action tools. Its fixed instructions are about 3,000 tokens long on purpose. In our tests GPT-6.2 Sol reused them after a pause of five minutes or more only above roughly 2,700 tokens. Measure the cache again before shortening the examples in [its procedure](../inference/skills/roles.md).
3. For an unresolved change, Kite can retrieve scoped evidence with citations. A change with a known destination can steer that topic or a matching private worker directly. An event cannot select a worker outside the current routing list. A changed revision invalidates the selection.
4. Go applies the [delivery policy](findings.md). A wake and an interruption are separate decisions. Critical events bypass ordinary batching. Quiet hours and the owner’s rules still apply. A routine update waits while a message is being answered or for up to an hour after Pip asks a question in that conversation. An urgent alert needs an immediate safety risk or irreversible loss, and [only some sources may ring at night](findings.md#what-may-ring-at-night).
5. Any external creation, update, deletion or send must use the connector’s [exact approval flow](connectors.md). A private finding, memory, generic permission card or worker response cannot release a connector operation.

The existing concurrency limits remain in force. Checks have no daily cap. Disabling connector checks stops automatic connector assessment and meeting preparation. Private work shares the available background slots with regular connector and scheduled work. The worker alternates their admission order under sustained load, while reserving capacity for owner input and incidents. It is accounted per attempt, separately from scheduled occurrences. Monitor tokens and latency before increasing concurrency.

## From Main Chat to an existing project

For an unambiguous request, `route_topic` is exclusive. The server rechecks an active topic revision, links the Main Chat acknowledgment, and enqueues the owner’s text in the topic under the same sync clock. An optional excerpt must occur verbatim in the request. The project uses its own history and ordinary steering, review and retry rules. No file, notebook, implicit approval or surrounding conversation moves. For a destination choice, the original request goes to the selected topic. The answer stays on the question card.

Use `forward_topic` for facts requiring no new work. An explicit one-off question stays in Main Chat.

## A private investigation

Use `review_together` for two to four distinct private questions. Supply shared relevant facts in `detail` and one question per entry in `parts`. Optional `at` is the earliest return, not a delay before starting. Children run independently under existing admission limits. They receive no tool or connector grants. A correction to a waiting group steers its active children and reopens completed reviews. A cancellation retires the entire tree. After the requested time and settlement of all children the speaker receives one private callback. Failed reviews are reported as gaps. A speaker can return `NO_UPDATE`. Only the ordinary approval path can release an external write.


Suppose Robin needs to compare two routes while conversation continues in a travel topic. It can submit `start_worker` with an objective and an exact current owner excerpt. It may grant up to three specific revisions it opened or one narrow section, such as `topic:lodging`. A section is pinned to the matching records visible at handoff. Only an optional short `goal` label goes to Wren. Leave out anything personal. Topic web research uses the existing isolated `research_topic` flow.

| Operation | Effect |
| --- | --- |
| `start_worker` | Starts immediately or at an optional `at`. A parent may also set a future start on a private child. |
| `message_worker` | Steers a running job now or schedules a future check on an idle worker in this conversation. |
| `wait_for_change` | Parks a root assignment with its finding, missing evidence, signal revision and condition for resuming. A routed event or new parent instruction can resume it. |
| `report_result` | Stores a private report. A speaker can retrieve it through `read_worker`. A child signals its parent. |
| `wake_parent` | Returns a result immediately or at a future `at` to the assigned parent. A speaker can return `NO_UPDATE`. |
| `ask_owner` | Asks the speaker to open an inline question. An unambiguous card resumes the waiting worker when answered. Declining cancels the job. |
| `propose_action` | Gives the speaker a suggestion. Only a validated proposal can enter the owner’s existing approval flow. |
| `sleep_until` | Schedules a continuation before the assignment deadline. A relevant signal can wake it sooner. |
| `cancel_worker` | Invalidates the assignment and descendants, clears private content and retires pending callbacks. |

A scheduled start performs work later. A scheduled return delivers an existing finding later without re-running the investigator. Times must precede expiry. The worker releases due reports under the sync clock, checks grants and parental revision, then queues the private callback in that transaction. Corrections can supersede a return. Pause and Quiet initiative suspend admission. A handoff grants no tools or notification exemptions. It is scoped to the assignment tree. It cannot target an arbitrary agent, device or another owner's jobs.

A parent can delegate a subquestion up to two levels deep. Children share the root deadline and cannot enlarge access. Workers receive no general chat history or ambient connector rights. The default private assignment expires in seven days. PostgreSQL owns jobs, revisions, callbacks and signal order. Core NATS carries admission, steering and bounded lookups. JetStream holds the acknowledged result. A worker restart can reconcile the same attempt without submitting another model turn. A missing steering revision supersedes the result. If an owner message arrives while a restricted worker report is being reviewed, the conversation must answer that input before marking it handled. The private report stays out of later history. An unknown provider outcome is never treated as an admission refusal.

### When a check fails

- **The worker fails.** A provider error, an unusable report or an expired claim ends a private check. In the same transaction the speaker of that conversation gets a private notice that there is no result. The check is not run again. It stays under **Needs you** as "Couldn’t finish" until the owner closes it or the assignment expires. A subquestion reports to its parent and a review to its group. Cancelled work stays silent.
- **The speaker's turn fails.** A finding, a question or a notice gets one more turn after five seconds, and only if the provider itself reported the error. A lost connection, a timeout or an expired claim leaves the outcome unknown and is never repeated. The allowance is stored with each callback, so a restart can't renew it. Callbacks that share a turn also share its failure. An outage therefore costs two turns for a batch of reports, not two for each.
- **The owner writes first.** Their message joins the waiting report and may use connected tools, so that turn is not repeated. If it fails, the message follows as its own turn.
- **A question can't be asked.** If its turns fail, nobody could answer it. The check then counts as failed and is reported like any other. A notice that fails is never reported again. The owner's list still shows the check.

## Learning and recovery

Migration 117 adds revision-linked learning events, reference-only Dreamer inputs and public research checkpoints. Keep the database and content volume together. Dreamer uses the private Owl queue. A topic agent may call `hint_dreamer` with a verbatim fragment of the current owner input. The server stores a flag on the source turn. It never treats the flag as consent or copies a topic transcript into Main Chat. Only owner statements can support a candidate. Archived topic responses supply context only.

Scheduled checks revalidate pinned account access. Bounded retries cover confirmed capacity refusals only. Timeouts and lost results remain terminal, except for one-time public research, which [continues from its saved reports](chat.md#a-research-team). The worker rechecks the schedule revision, topic limits and run ID, and consumes the normal daily reservation. Partial reports are reusable only within that same public brief, for a week.

## Preference patterns

**Saving notes.** Pip keeps what will still hold later and leaves out remarks about particular messages. What the owner says about received updates becomes a rating through `rate_update`, which needs an alert found or quoted in that turn. Before a note is saved, the server asks once about everything unclear: an undated note that refers to a moment, and saved notes on the same subject that it may replace or repeat. An unchanged note then goes through. A compared note is never recorded as a source.

**Finding notes.** A search matches any subject word and ranks rare words first, in the worker and without an index. If nothing fits, it returns the sections that hold notes.

**Learning pace.** Dreamer reviews Main Chat ten minutes after the owner stops, at most every six hours, once there is enough new text. After eight reviews without a confirmed suggestion it waits a day, after fourteen two days. A confirmation restores the pace. Topics are reviewed every two days.

Owl may propose a decision criterion, a communication preference, a routine or an avoidance pattern from two distinct consistent first-person statements in one active conversation. Synthesized suggestions require review. The Apple editor shows up to three eligible owner statements from that same book. Edits and forgetting retain the existing withdrawal checks. Confirmation preserves the proposed category. Explicit instructions take precedence and no preference grants permission.

## Briefs

Morning orders time-sensitive items by the owner's local cutoff. An approaching obligation is included only when the owner owes it. An internal check is not a user deadline. Completed work already covered in a brief can be skipped. Evening suppresses unchanged tasks and decisions already presented that day. It can show that the topic has research queued before morning without revealing the search brief. A queue entry does not guarantee execution. Quiet hours and existing budgets still apply. If a calendar could not be read, a brief that covers the calendar says so. An unread calendar alone sends no brief.

**Day context.** Confirmed working days take precedence over a weekend guess. During active automation Lark can classify up to twelve fresh, permitted calendar labels for the local day. The classifier has no tools or memory access. It can run for up to three distinct snapshots per day. A vacation or day off needs an all-day source. A busy day needs at least three timed entries. The worker rechecks the calendar before accepting a result and periodically expires unsupported estimates. Day records contain a date, a classification and a fingerprint. Old records are pruned after a week.

Routine work notifications can wait during time off. On busy or travel days they can be delayed by an hour. Existing explicit rules, quiet hours and priority exceptions still apply. A vacation or day off holds while its calendar entry is still there. Other changes in the calendar, a missed renewal or an unreachable calendar do not end it. Removing the entry does. A calendar marked as work counts here outside work hours too, although its events keep their own timing. The first workday after a recent vacation can bring a catch-up with outstanding items. It waits until every calendar was read and today was classified, at most until an hour after work starts. Use [Main Chat to correct the day](web.md#today-only).

**Daily selection.** Lark can prepare a brief in the fifteen minutes before morning delivery or 18:00 local time. Without quiet hours the morning target is 08:00. Change-only morning routines use their own scheduled time. These private jobs can consume model quota. The worker compares current items with the last four daily briefs from the past 48 hours and flags matching sources. Lark selects current source IDs, can offer a short next step and can return an empty selection. The worker keeps due items, reminders, decisions, upcoming invitations and conflicts. Held notices retain their own delivery rules. If the evidence changes or a response is unavailable, the worker falls back to current local facts. Manual previews and explicit full agendas keep their requested sections.

**Meetings.** The Google connector uses the primary calendar of each connected account. An invitation present in several of them is prepared once. Candidate mail and file titles come only from the account that holds the invitation, and that calendar’s area decides when the brief may arrive. An active meeting digest in Main Chat that covers the calendar replaces this automatic brief. Eligible timed, busy invitations have another participating guest or a validated Google Meet link. Declined, cancelled, all-day, excluded and muted entries are skipped. The connector computes opaque invite and audience fingerprints. The meeting worker receives no guest list, raw invitation or conference link. It can compare related mailbox snippets, Drive titles, and active project blockers or next steps in the local snapshot.

Kite can prepare within 48 hours when supporting evidence exists. Lark refreshes within 30 minutes. At ten minutes to start, Go rechecks the live occurrence, quiet hours and delivery allowance. Late arrival can still produce a brief before the start. A validated link is attached locally. The same occurrence cannot produce a second reminder after resync. A move changes the slot. A matching recurring invitation can reuse an unexpired preparation while participants and evidence remain the same. A cancelled event loses its current Join action. With investigations off, reminders use only calendar details and no meeting model turn. Already delivered chat messages are history.

## Verify locally

Run `sh deploy/chat-test.sh` against its disposable Compose project. The roles suite covers scoped recall, correction during generation, delegation and cancellation, private replies and a recovered worker question. `sh deploy/smoke.sh` exercises the legacy upgrade and restore path.

In **Activity**, open a row to inspect the role, model when reported, requested effort and speed, searches and notes opened. These counts do not identify a note. Missing provider usage is unknown. The private report, prompt, user text, note contents and search words are excluded from the activity projection. See [memory and erasure](../docs/memory.md) for retention boundaries.

## For You assessments

The reminder worker queues a topic-scoped assessment only when fresh eligible evidence is available and background work is allowed. At most twelve new ranking jobs can be admitted per rolling 24 hours, at least ten minutes apart. This includes a single replacement for a cancelled job or invalid response. An uncertain provider run is never retried automatically.

The existing private briefing worker reads anonymous source handles and short labels. It cannot call connectors, change a task, or send anything. The queue stores the evidence fingerprint and reloads current evidence before inference and on completion. For You reads the cached choice for the same evidence and day. It can still show factual items and verified comparisons without a model result. Exact dismissals, calendar constraints, deadlines and explicit user ordering remain server checks.

A new project outline can give each milestone earlier prerequisites. Owner-created workflows may link their writes to the task revisions in that outline. Do not replay an operation if confirmation is missing. A dependent step that consulted an expired result or one lost on restart requires fresh review. Earlier confirmed changes remain in effect.

