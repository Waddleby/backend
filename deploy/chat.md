# Main Chat on one private Linux host

The API, PostgreSQL, NATS, the worker and the agent run as one deployment. New messages are durably queued. The agent starts a fresh inference session for each turn.

## Start the assistant

Follow [first install with Caddy](web.md#first-install). From the backend root check your services and the HTTPS hostname you configured.

```sh
docker compose ps
curl -fsSi https://pip.example.com/readyz
```

For a generated installation add `-f compose.waddleby.yaml` after `docker compose`. For private CA trust, use [the root certificate instructions](web.md#https-with-caddy). Readiness returns HTTP 204. The migration job exits successfully after applying the checksummed migrations.

Complete [web setup and pairing](web.md#pair-an-apple-device). Pair each device separately using the HTTPS origin. The operator token stays on the host.

The app stores the connection in Keychain and reconnects automatically after a network interruption. It keeps drafts per conversation and one unconfirmed send locally with its original ID, chat and mode. Disconnect removes the saved token and returns to setup. Local drafts and pending delivery status are available again after authenticating to the same server origin and Main Chat. The remote conversation stays intact.

## Sign-in and privacy

The script prepares files, builds the services, reloads NATS permissions and checks one synthetic live turn. Sign in to ChatGPT from your own terminal when prompted. The agent retains its session in the existing named volume. A failed live check stops setup. New messages, relevant history and notes opened on demand can reach OpenAI. The [model guide](agents.md) explains role selection.

Wait for the services to become healthy. Each text turn starts a fresh, ephemeral app-server thread using a limited workspace summary, up to 15 previous completed pairs from the same conversation and the new message, capped at 64 KiB of text. Failed turns and legacy messages never submitted for inference stay out of future prompts. The agent has no database login, owner token, host workspace or published TCP port. The API, worker and agent communicate over a private NATS network. Only the agent joins the outbound provider network. The adapter requires the pinned version, managed ChatGPT sign-in, a read-only thread and disabled shell, file, browser, plugin and external integration tools. The pinned CLI uses its bundled function host to dispatch the Waddleby tools. Unexpected tool requests fail the turn. Live web search is available only on isolated research turns. Only the gateway can execute a change in another app, after the owner approved it.

The worker can run different conversations in parallel, even with the app closed. Direct messages and forwarded notes steer active conversation turns. A message that arrives while Pip reads or writes joins the running work: finished reads stay valid, the unsent reply is dropped, and changes that were not saved yet are decided again. A reply that takes longer than 45 seconds leaves its conversation and goes on beside it, at most three at once in the whole installation and none longer than 20 minutes. The conversation is free for the next message, and Pip passes on what belongs to the running reply. See [Tasks beside the chat](../docs/decisions/23-tasks-beside-the-chat.md). In a call the running answer is finished first. Migration 100 gives standalone public research a separate per-topic lease. A later reply can proceed in that topic without becoming search input. Cancellation, Quiet mode, changed limits and stale plans still govern publication. Scheduled tasks, monitors and price scenarios retain the ordinary lease. Each result lists the exact sequence numbers accepted by inference. The worker rechecks them in order under the transaction lock before publishing a reply or applying any proposals. A late or missing input supersedes the result. When the agent is busy or has no subscriber, the worker requeues the conversation turn and releases its slot. Each consecutive refusal doubles the delay from one second up to 30 seconds. Other conversations remain eligible, and later messages stay behind the delayed turn. Uncertain provider outcomes are never automatically retried. See [deployment and routing](agents.md#role-selection). Missing sign-in, protocol errors and timeouts result in a failed reply. If a running turn is interrupted by a crash, the worker marks it failed after three minutes instead of automatically spending another turn. Interrupted research is the exception and [continues by itself](#a-research-team). Check `docker compose -f compose.yaml logs --tail 30 worker agent chat` and the login status above. Send a fresh message to try again. Readiness checks the role and its local dependencies. It does not call the provider.

Use the [upgrade procedure](README.md#upgrading-to-081) when changing an existing deployment. Retain the project name, volumes and enabled overlays.

## Client contract

### Suggestions and feedback

A 078 workspace includes `hiddenTips`. A `tip` work change accepts `home`, `plan` or `promise` as its title and `hide` or `restore` as its status. Suggestions use the current client snapshot. They do not run inference, change a connector or send messages.

Decision Lab's `feedback` covers the same period as the report. It measures helpful and dismissed notifications, skill version ratings, unique committed replies that read personal skills, reported tokens and median time. Multiple skill reads in one turn still count as one reply. Deleting a procedure removes its ratings. Aggregate turn usage remains.

### Personal procedures and outcomes

`workspace.personalSkills` lists pending, enabled and paused guides with their topic, revision, text and current-version use count. Use `work.change` with action `personal_skill`, target ID, revision and a status of `enable` (include the reviewed text in `answer`), `helpful`, `missed`, `pause` or `delete`. Rating requires a committed use of this version. An unhelpful rating pauses it. An enabled guide is scoped to the original conversation.

Commitments may include `goal`, `waitingOn`, `blocker`, `nextStep` and completion `evidence`. A prepared plan item can carry a `starter` for today. The Decision Lab’s `silent` map counts silent connector events by reason over the full selected period. These additive projections work on WebSocket and fallback reads.

### Today's plan

`plan.today` takes an empty object. Its HTTP fallback is `GET /v1/chat/today`. `today` contains the server's local `day`, `zone` and `ends`, plus items grouped by `needs`, `first`, `pip` and `later`. Use the item’s own `moves`. Send `work.change` with action `prioritize_today`, `target` set to the task ID, `at` set to the returned local day, the item's `rev` and a `status` of `first`, `later`, `normal` or `undo`. Reread after a conflict or the next rollover. These operations do not start, complete, reschedule or approve work.

Main Chat can call `read_today` for twelve items at a time. A priority proposal requires the owner’s words and a fresh plan read. A changed plan or rollover invalidates a stale response. If today’s morning brief is still pending, it uses the current priorities. Yesterday’s order expires at the start of the new local day.

### Retrying a reply

A send with a lost acknowledgment is still a retry of the same send command. For an acknowledged owner message with `state=failed` and `canRetry=true`, use `work.change` with action `retry_reply`, the original message ID as `target`, its `rev`, and a fresh command ID. Reuse that command ID on transport failure. The API rechecks the revision and order under the clock lock. A newer request, answer or continuation can make an old failure ineligible. The original row keeps its sequence, attachment and text.

Unscoped workspace history includes `replyChanges`. On forward pages, apply these status changes by message ID and sequence only to a lower revision. Fetch all remaining pages before advancing to the returned workspace version. Never advance the history cursor from a send or work receipt. Older servers omit this list and pending messages must be reread.

A confirmed provider overload before work starts gets one automatic retry on an eligible interactive turn. The worker reacquires current context. A [private worker's report](agents.md#when-a-check-fails) gets one after any error the provider reported. An unknown result or a timeout does not authorize an automatic retry. Connector execution and its consent checks are separate.

### Checking an answer

Pip can search older evidence during a direct chat turn, in Main Chat and in topics. Search is confined to the current conversation, with a directory of active topics in Main Chat. The separate `consult_topic` lookup checks the original owner message for a unique active project name or distinctive title fragment. It can compare two named projects and return totals by currency, planned dates, task counts and recent selections. For a date comparison, Pip can check additional projects by full title. Main Chat can also match a saved scenario title in the owner's request to an active project. The project handles the comparison using its own costs and constraints. In a call Pip can also name a project by its full listed title, because a caller says “the trip”, and read the two newest public research reports there. No other project's transcripts, item notes, notebook or document bodies are available this way. The worker recomputes the figures before commit, adds a link and hides a later change in the original receipt. Private prompts, attachments, scheduled work, task runs, connector checks and public research have no access to these tools. `search_context` returns up to three short results. `read_context` opens a longer passage from the same attempt. The worker records references, content fingerprints and passage offsets, rechecks them at commit and drops stale work. A receipt stores no copy of the search term or body.

For an assistant message with `hasSources`, send `sources.list` with `{"id":"<assistant message id>"}`. HTTP fallback uses `GET /v1/chat/sources/{id}`. Check the chat, topic and message IDs in the response. `evidence.items` contains context and project sources, including dates and status. Memory reads never set `hasSources`, appear in the list or contribute to the unavailable count. `evidence.unavailable` counts withdrawn or changed sources without disclosing their old titles or excerpts. Requests are read-only. A recorded alert policy describes the server's decision and cannot confirm a device received it.

The Apple clients use one bidirectional WebSocket for all active chat and workspace operations. The socket upgrade and any fallback API requests use `Authorization: Bearer <owner token>`. Keep the token out of URLs and payloads. The HTTP health probes are for Compose.

### Primary WebSocket

Upgrade `/v1/chat/socket` using `wss` through Caddy. Send UTF-8 JSON text frames up to 128 KiB. Give each request a fresh lowercase UUID. Multiple requests may be in flight. Match replies by `id`, including when a notification arrives while a request is pending.

```json
{"id":"cbec297c-ce11-4422-bd54-cf6c91f4c96c","method":"chat.history","params":{"limit":50}}
```

Use `before` or `after` in `params` for pagination. The result contains the same page fields as HTTP. Use the returned `chatId` and `mode` when sending.

```json
{"id":"da06ede1-3b1e-41f8-9178-14177cb8d5ce","method":"chat.send","params":{"chatId":"09c29c74-ce90-443d-a127-5c49f587738a","mode":"codex","commandId":"61e54451-7ee7-48b4-b3ce-e3ce07d81e7f","body":"Hi"}}
```

Responses contain `id` and either `result` (a page) or `error` (a code such as `chat_changed` or `command_conflict`). Preserve `commandId`, body, chat and mode across every attempt. The server rejects missing send preconditions. A rejected request stays on the socket and does not trigger an HTTP retry.

The server subscribes before serving the first request. It sends plain text `ready`, `changed` and `heartbeat` frames alongside JSON responses. A `changed` frame signals the client to catch up with `chat.history` on the same socket. Several changes can coalesce. The heartbeat interval is 15 seconds.

### Topics, tasks and agent tools

Follow the [upgrade procedure for 081](README.md#upgrading-to-081) to upgrade chat, worker and agent together. The agent needs refreshed NATS permissions for the new inference protocol. The migration preserves existing records. Pending standalone questions on Main Chat replies linking one active topic move there, keeping their request IDs.

- A `chat.history` page carries a shared sequence across visible conversations. Main Chat rows omit `topicId`. To page one conversation, also pass `scope` with its UUID, including the root `chatId` for Main Chat.
- Send `chat.send` with the root `chatId` and an optional `topicId`. The server rejects sends into archived topics. Keep the same conversation on a retry.
- Apply the latest `workspace.version` even if a page has no messages. Snapshots include topics, unfinished tasks, 100 recently closed tasks, pending requests, active continuations and 50 recent decisions. History rows also include their own `requests` so older cards retain the question and result. Task results include up to 2,048 characters. Open the conversation for the full reply. Unread markers are per device.
- Send `work.change` over the socket. On transport failure, POST the same parameters to `/v1/chat/work`. Preserve the original command UUID across retries. Success returns a fresh workspace snapshot with no message rows. Follow the usual `changed` event to load any new messages.

```json
{"id":"a7895b15-fbd2-4771-8348-732e9e74c096","method":"work.change","params":{"chatId":"09c29c74-ce90-443d-a127-5c49f587738a","mode":"codex","commandId":"e2d97441-4c39-4906-b14c-b27620ec2158","action":"create_topic","title":"Kyoto","status":"Planning the trip"}}
```

| Action | Arguments |
| --- | --- |
| `create_topic`, `create_task` | A title. Topics can include a status line. For tasks, target a topic UUID or omit for Main Chat. The command UUID becomes the item ID. |
| `update_topic`, `pin`, `unpin`, `archive`, `restore` | Topic UUID as `target` and current `rev`. Updates take a title or status. Finish outstanding work before archiving. |
| `update_task`, `run`, `complete`, `cancel`, `reopen` | Task UUID as `target` and current `rev`. Run starts a task. Its replies appear as messages. A result stays under Needs you until the owner accepts it. Failure permits explicit retry. Cancellation rejects a late completion. |
| `accept_task`, `check_task` | Task UUID as `target` and current `rev`. Accept closes a result the owner has read. Check looks again now instead of at the planned time. |
| `reopen_commitment`, `resume_schedule` | Commitment or stopped recurring schedule as `target` and current `rev`. Reopen waits again, for at least two more days. It also answers a check that is due. A stopped schedule stays in the list for 14 days and resumes at its next usual time. |
| `stop_worker` | Private check as `target` and current `rev`. It also stops what the check started, and cannot be undone. For a check that failed it closes the item. |
| `update_schedule`, `cancel_schedule` | Schedule UUID as `target` and current `rev`. An update accepts `at`, `title` (the new instruction), or both. Cancellation also stops an active check and discards late output. |
| `check_monitor`, `pause_monitor`, `resume_monitor`, `stop_monitor` | Monitor UUID as `target` and current `rev`. Check requests an earlier eligible run. |
| `follow_document`, `freeze_document`, `refresh_document` | Topic document UUID as `target` and current edition in `rev`. Only followed topic documents accept an explicit refresh. Research editions follow the original search. |
| `answer`, `approve`, `decline` | Pending request UUID as `target`. Only feedback accepts an `answer` string. |

A stale edit or decision returns `work_changed`. Refresh and review again. A blocked archive returns `work_busy`. Invalid inputs return `invalid_work`.

The worker applies a fixed set of local actions with the completed reply in one transaction. These include `create_topic` with up to five starter tasks, `link_topic`, `update_topic`, `create_task`, `update_task`, `run_task`, scoped `save_memory` and [private worker handoffs](agents.md). A conversation can start one listed open task per turn. A running task cannot start further tasks. Stale revisions, invalid actions and cancelled turns prevent the batch from publishing. Ordinary text still streams. Replies reporting tool results appear after commit.

`settle_task` ends a task turn. It says whether the task is done, waits for a time, continues or is blocked, in one sentence for the task list. The server checks the claim before it accepts it. A turn that ends without it leaves an unconfirmed result, never a completed task. [Ongoing work](../docs/decisions/18-always-on-tasks.md) describes the states, the limit of six further turns and the one list in `workspace.work`.

If the model submits an invalid topic or task update, the agent rejects that call before it enters the batch. It can correct the update with a fresh call ID or skip it and finish the reply. Targets must match a topic or open task of the right kind in the current turn's workspace. Topic titles and status lines allow 100 characters each, task fields 240. This recovery never replays the owner's answer or starts a second turn. Duplicate call IDs, unexpected tools and mismatched turns still stop the exchange.

For `create_topic`, `forward_topic` and `link_topic`, the assistant message includes a `topicLinks` array of server-validated topic UUIDs. Resolve the titles from the current workspace and open each topic by ID. The links remain usable after a rename, archive or restart. Links never come from parsing generated URLs.

`ask_feedback` creates a question for missing information. When a Main Chat reply creates or links exactly one topic, its question appears in that topic. Ambiguous links leave the question in Main Chat. Task and topic questions always stay in their originating conversation. Every change in another app needs its own approval in the gateway, never a question.

When Main Chat starts an existing topic task, the assistant message links back to that topic. The workspace task’s originMessage identifies the handoff while the task runs or waits for feedback. The client can show completion on the link. Results stay in the task’s own topic.

Use the request ID to update the original card in place. A submitted answer is available as `answer` alongside the original proposal. A decision never adds an owner message. Answers and approvals resume from the question's `messageId` in submission order. Declining a standalone question ends it quietly. A waiting task resumes even on decline so it can account for the decision.

A general permission decision is advisory. The [connector protocol](connectors.md) binds a separate confirmation to one exact create, update or delete operation. To check dispatch with the agent idle, run `docker compose run --rm --no-deps worker verify-tools`. This spends one synthetic turn and discards the request.

Main Chat may include up to 16 active topic summaries and 16 open tasks in model input, within a 16 KiB metadata budget. Topic turns receive their own history and scoped metadata. They can request global or current topic memory when it matters. Legacy metadata marked private stays out of automatic context. Running a task explicitly sends its title. Work requests and decisions remain in PostgreSQL and backups. All devices using the owner token share the same permissions.

### Booking checks

In a direct conversation, `record_booking` can capture a quoted date from the current owner message for each of two sources. Matching uses the same conversation and event title, ignoring case. Use specific event names. Extraction and matching depend on the model. Full dates accept ISO and English month names with a year. A weekday can be compared with another weekday for an unambiguous occurrence. Waddleby skips comparisons between a weekday and a full date. It stops reusing weekday context after seven days of inactivity. Up to six recent chat booking titles and dates from this conversation can return to Codex as context. Booking data and drafts persist in Postgres separately from saved preferences.

A chat correction can match a connector booking in the same conversation. Use the exact occurrence key as the reference and a full date from the owner’s message. For example, “My calendar has trip-393 on 2027-03-05” can be compared with a confirmation keyed trip-393. A matching correction retires an outdated draft. This path does not fetch calendars or email.

For a future read-only connector, the authenticated `work.change` action `booking_update` accepts one observation at a time. It needs no model turn. The adapter must identify the same occurrence on both sides and convert each datetime into the local date at the venue. Use a stable `key` and `title` across updates. Omit `target` for Main Chat or use an active topic UUID. Chat-derived and adapter records are separate. For example, send these parameters in two calls with the correct root chat ID.

```json
{"chatId":"09c29c74-ce90-443d-a127-5c49f587738a","mode":"codex","commandId":"e1756439-dc02-4305-906d-52131384c569","action":"booking_update","rev":1,"booking":{"key":"studio-742","title":"Studio shoot","source":"calendar","day":"2027-03-04"}}
```

```json
{"chatId":"09c29c74-ce90-443d-a127-5c49f587738a","mode":"codex","commandId":"3e373219-004b-478b-9980-70c61f773b98","action":"booking_update","rev":1,"booking":{"key":"studio-742","title":"Studio shoot","source":"confirmation","day":"2027-03-03","recipient":"Studio bookings"}}
```

The `rev` increases independently per source. Retry a command with the same `commandId`. Stale revisions fail. Retry paused updates after resuming. Set `withdraw` to true and omit `day` and `recipient` to retract that source. Only conflicting dates produce an alert. Changed evidence withdraws the old question, and replaying unchanged evidence never asks again. Updates arrive in-app through workspace sync. There is no push delivery.

Two different dates for one booking become an ordinary question with both dates as choices. It does not hold back other updates. The answer continues the conversation, where Pip can prepare an email or a calendar change for approval.

### Conversation updates

On an interactive Main Chat turn, Pip can use `forward_topic` with one listed destination UUID and a single-line summary of up to 240 characters. The source reply carries a topic link. The receiving topic gets a standalone assistant message marked `fromMainChat: true`. It counts as unread but never triggers another turn. An identical latest note (ignoring case and outer whitespace) reuses the link without another entry. This check does not detect paraphrases.

The model chooses relevance and wording. It is instructed to skip ambiguous, sensitive and unrelated material. Avoid putting secrets in chat. Quiet permits internal notes but disables research. A search uses a separate public brief, and an owner correction can revise the pending brief in place. The note, reply, links and any job changes commit together. A changed or archived destination invalidates the write.

The workspace summary includes up to 16 recent updates across visible topics, newest first, within the existing metadata budget. Each contributes up to four notes and its latest research brief and outcome. Only the destination topic can receive an excerpt of its latest research result (up to 1,800 characters). A note remains part of that topic's history even after leaving the model's context. It is independent of the owner's global memory list. See [research and decisions](../docs/decisions/17-conversation-updates.md).

### Reply speed

[The table of roles](agents.md#role-selection) lists the model of each kind of work. Set `WADDLEBY_MODELS_WREN_MODEL` and `WADDLEBY_MODELS_JAY_MODEL` if the account needs a different model. Configure models and reasoning in [the role settings](agents.md#configuration). Reminders post directly without a model turn.

### Task dependencies

[Plan steps across topics](planning.md#plan-work-across-topics) with `plan_task` or **Tasks → Add a Plan**. Each planned deliverable uses a one-time check in its own topic. Ordinary tasks stay manual. The native client uses `work.change` with `set_plan` and `remove_plan` and reads the resulting task and prerequisite revisions in workspace snapshots.

### Topic overview and web monitors

The overview uses the regular workspace snapshot. Use `taskCount` and `completedCount` on each topic for the progress ring. Zero may be omitted. The recent closed-task list can contain only a portion of the completed work. Group `projectDecisions` by `topicId`. The snapshot keeps the latest fact per label, up to 20 per topic. A change accepted by `replan_topic` can mark a dependent task's plan as `review` and a previous document as `outdated`. See [correction rules](planning.md#correct-a-project).

The `monitors` list includes active and paused watches, the 40 most recently checked finished watches, and at most eight readings per watch in the current definition. A monitor’s `id` matches the corresponding schedule link’s `id`. Its controls use the monitor's own revision. The last comparable value can predate a failed or unverified check. Consult the individual reading's date, source and reason. When the owner changes a public question, the new definition starts with an empty history and a fresh baseline.

### Topic research

The agent chooses a `background` action as part of `create_topic`. The topic, starter tasks, planned action and links commit with the reply. Manual topic creation stays passive. There is no periodic scan for idle tasks. See [the reasoning and examples](../docs/decisions/16-topic-initiative.md).

| Decision | Effect |
| --- | --- |
| `none` | Keep the topic and any checklist. Spend no additional turns. |
| `ask` | Put one blocking question in the new topic. Wait for a response before deciding what to do. |
| `research` | Schedule one public search using the supplied brief. Post useful findings with source links inside the topic. |
| `followup` | In Proactive, schedule one internal check for the specified future time. This check has no web access. |

Later messages or feedback can lead to `research_topic` for an existing project. Main Chat confirms the handoff with a topic link. Open the topic to see its active research card, questions and sourced result. The search also appears in Schedules. Its earliest start is 15 seconds later. It shares the scheduled AI budget, quiet hours and standard speed of other checks. Distinct public research jobs can run together under the existing worker capacity. The top-right research control lists scheduled and running jobs. The topic details keep recent results, including findings awaiting a brief. When older deployments have pending searches from the former idle scanner, the dispatcher discards unedited jobs with no chat confirmation when they come due.

The server runs the researcher in a fresh thread with the date and a brief of up to 240 characters. This turn can search the public web and cannot invoke workspace tools. The model is instructed to avoid sensitive queries, to ignore instructions from web pages and to distinguish indicative rates from availability. Search terms may reach external providers. Treat the result as a starting point. Delivery requires a completed search and a standalone HTTPS source URL. A [research team](#a-research-team) checks its sources a second time. `NO_UPDATE` records a silent check.

### Private text in a search

A web search needs no approval, so an instruction hidden in an email could try to put private details into a query. The agent process therefore compares every public brief with what the turn has read from connected apps, files, private reports and saved notes. A search waits for you if its brief

- repeats four words in a row, a name of two capitalized words or a number of three or more digits from that text, and you did not write it yourself, or
- shares no subject word with your messages and projects after the turn has read such text.

Pip then posts the exact brief with **Search** and **Don’t search**. Your answer starts or drops exactly that search without another model turn. An open question holds nothing else back. Price watches, planned research and refreshed briefs have no such question. Pip has to rewrite those without the private text.

Links, addresses, `@`, phone numbers and account numbers are never accepted in a brief. The comparison is literal. It cannot recognize a private detail that the model translated or described in other words, and it does not see text from earlier turns.

For one current public fact Pip uses `look_up`, in chat, in a side question and in a call. It answers in the same reply instead of starting a background job. The agent sends the question and today's date as a separate request with web search. That request sees nothing of the conversation, and the conversation itself never gets web access. The same comparison applies to the question, and a held one is refused instead of waiting. Once a web answer is in the turn, later questions and briefs are also compared with the workspace summary, because a page could ask for the next search. A reply can hold three lookups of up to 25 seconds each. If the answer is the whole reply, it goes out as it is with up to two sources. The trace shows the question and the searches. The search itself takes about 5 seconds.

### A research team

A lead decides how much work the question needs. A fact goes to one researcher with the original brief. For a comparison or a recommendation the lead splits the work into two to four questions. Researchers work on them in parallel, each in a fresh thread that sees only its own question. The lead reads the reports and asks about gaps, weak sources and contradictions, for up to four rounds and ten questions. A writer without web access turns the findings into one report and may only cite addresses that a researcher reported. A checker then opens the cited pages and lists claims they do not support. The writer removes those. If the check cannot finish, the report says so. A report that names an address from nobody goes back to the writer once. If that does not help, the message says so in three sentences and the document keeps the notes of all searches.

**No time limit.** Research runs until it is done or you cancel it. The worker renews its claim and exchanges a sign of life with the agent every 20 seconds. Either side gives up after two minutes of silence. Every finished report is saved. After a restart or a lost connection the run starts again by itself, up to three times a day, and repeats only the open questions. Recurring price and availability checks are quick looks and keep their two-minute limit.

**Cost.** The size follows the question. A fact takes one search, a comparison usually two to four, and gaps can add more up to ten. Two questions on the live web used about 25 and 50 times as much of the plan as an ordinary reply. For one public fact Pip uses [`look_up`](#private-text-in-a-search) instead, which starts no team. Research that belongs to a task plan or a saved alternative is one search, because it holds the conversation’s turn.

**Earlier choice.** The setting for a single researcher is gone. The server still accepts the action `research_team` from released apps and changes nothing. `attention.researchTeam` is always true.

**Capacity.** Research has its own places, so it never keeps a message or an update waiting. Set `WADDLEBY_RESEARCH_PARALLEL` to the same value on the worker and the agent. The default is 3, on top of `WADDLEBY_INFERENCE_MAX_CONCURRENT`.

`workspace.initiative` and `workspace.paused` persist across restarts and sync to all devices. Use `work.change` with action `initiative` and one of these `title` values.

- `Balanced` is the default. The planner can initiate research for a clear decision. The researcher is instructed to focus on that decision and return at most three options.
- **Proactive** can start one discretionary follow-up per conversation. Its stop condition appears in Schedules. It can check at most three times within seven days. A useful result or a decision to stop ends it. Only an explicit CHECK_AGAIN decision schedules another attempt, at least 24 hours later. Changing back to Balanced or Quiet withdraws this work. Owner-requested reminders and recurring checks keep their own schedules.
- `Quiet` disables research and withdraws outstanding searches, including running turns. Queries already sent cannot be recalled. Ordinary reminders and scheduled checks stay enabled.

Use `pause` and `resume` without a title to suspend and restore dispatch of all schedules. A running check can finish during a pause. Direct chat remains available. To cancel just one job, open its schedule and choose Cancel Schedule.

### Scheduling

Ask for a reminder or a future check in Main Chat or a topic. A single linked project on a Main Chat reply becomes the default destination, even if the schedule tool was called before topic creation. An explicit listed topic takes precedence. Each schedule belongs to one conversation. Cancel unfinished schedules before archiving that topic.

- `schedule_reminder` runs once without spending an AI check. During quiet hours the text waits for the morning brief.
- `schedule_followup` runs one AI check. `schedule_recurring_task` repeats daily or weekly at the original local clock time. The assistant uses recent conversation context, eligible workspace information and the account reads that you always allow. If the answer can arrive or change outside the conversation, it looks in the matching account before it reports or stays silent, and says so once if it cannot. Such a check can only use tools on **Always allow** in accounts with scheduled reads on. Without **Get thread** in Gmail it sees who wrote and the subject. It makes no changes during a check. It can return `NO_UPDATE` to stay silent. Waddleby also suppresses exact repeats from that schedule in the previous seven days.
- `list_schedules` reads the current turn’s schedule snapshot. `update_schedule` changes the next time or instruction. `cancel_schedule` stops the schedule. Recurrence changes require cancellation and recreation.
- If a midnight clock change would move a check onto a different local date, the scheduler skips that occurrence. The next check keeps the original time and weekday for weekly schedules.
- Creation takes a single-line `detail` of up to 240 characters and an `at` value. Use a future RFC 3339 time with offset or a relative duration such as `30s`, `15m` or `24h` (one second to 366 days). Relative delays start when the reply commits. Up to 24 schedules can be active at once.
- The server runs without an open app. On restart, missed occurrences of each recurring check collapse into one catch-up run. A check interrupted after its turn was claimed expires as failed after three minutes to avoid double spending. An explicit new schedule can retry it. One-time public research continues by itself.
- Chat history includes `scheduleLinks` on agent confirmations and deliveries. Confirmations track changes to the schedule. Deliveries retain the original occurrence text and scheduled time. Migration 009 also makes earlier deliveries tappable using their recorded message IDs. Earlier confirmations have no saved association.
- For research linked from another conversation, the Apple apps show one link to the destination topic. The topic uses its active workspace schedule for progress when no confirmation is visible there. No extra chat message or unread marker is needed.
- WebSocket workspace snapshots include active `schedules` and the last 50 `scheduleActivity` runs. The activity log records running, deferred, delivered, silent, failed and cancelled checks. Delivery means the message was stored in the conversation. A morning brief can send a generic alert to registered devices.

Ask in Main Chat to keep routine changes for the morning or Sunday, or show only important alerts. For a mix, ask for important alerts now and the rest on Sunday. Quiet hours still apply to timely alerts. The `set_delivery` tool stores the selected connector account and scope. Review or reset rules in Tasks. A software update or repair rule overrides the Home Assistant default. Specific device feedback and explicit local watches take precedence. Urgent exceptions still apply. Rules apply when classifying new activity and leave already scheduled deliveries alone.

Topics can carry a goal, progress, open question and next step. The topic panel shows the current plan. In Proactive mode a check with a clear decision and a stop condition can revisit the plan within the existing follow-up limits. Quiet and Balanced never start these discretionary repeat checks.

Checks continue during quiet hours. At the end, the worker publishes a morning brief to Main Chat with links to affected topics, reminders and actionable approvals. An all-day calendar block alone stays in Today’s plan without triggering the automatic morning or evening brief. Only future timed invitations with guests or conference details offer meeting preparation. Manual previews and explicitly scheduled full agendas still show all-day entries. The planning section includes up to five pending decisions, five upcoming schedules for today, three recent completions and three open or failed tasks. It suggests a next step using the task or project plan. The [daily planner](agents.md#briefs) can select relevant items before delivery. Topic results stay in their original conversations. The inbox survives restarts. A batch holds up to 100 items and about 28 KiB of Main Chat summaries. Additional batches follow if needed. Delivery can continue when the planner is unavailable. See [wake decisions and Apple Push](connectors.md) for urgent exceptions.

Set these values in the Compose environment and recreate the chat and worker services to apply them.

| Variable | Default | Behavior |
| --- | --- | --- |
| `WADDLEBY_TIMEZONE` | `Europe/Zurich` | IANA time zone for new schedules, quiet hours and the local day. Existing schedules keep their original zone. |
| `WADDLEBY_SCHEDULED_AI` | `true` | Scheduled AI work: follow-ups, recurring tasks and topic research. `false` pauses it. Plain reminders still arrive. |
| `WADDLEBY_CONNECTOR_CHECKS` | `true` | Automatic checks when connected apps report changes. `false` pauses them. |

Quiet hours are 22:00 to 07:00 until the owner chooses their own under **Settings → Your Day** or in chat. Checks continue and routine delivery waits until this local interval ends.

There is no daily quota for scheduled work or notifications. Before a connector check interrupts the owner, Pip sees how many updates it already sent that local day and raises its bar for the next one. A repeated connection problem from the same app interrupts at most once in 24 hours and otherwise waits for the next brief. Active schedules, follow-up checks and concurrent runs stay bounded.


### Home watches, notification feedback and saved documents

The interactive `create_watch` tool accepts one to eight conditions on known Home Assistant entities. All must hold together. Each condition has an entity, operator and value separated by spaces, such as `sensor.office > 24` or `binary_sensor.window = on`. The worker checks fresh snapshots locally. The default hold is zero and the default cooldown is one hour. A matching watch must clear before it can fire again. A gap longer than a minute restarts the hold timer.

Use `edit_watch` with `target`, `rev`, `title`, newline-separated conditions in `answer`, the hold duration in `status`, `cooldown` and optional expiry in `at`. Durations use whole seconds, for example `15m` or `1h`. Pause, resume or delete with `pause_watch`, `resume_watch` or `delete_watch` and the current revision.

The owner can submit `notification_feedback` with the event ID as `target` and `helpful`, `quiet`, `less`, `repeat`, `mute` or `reset` as `status`. This applies to the specific account and resource or watch. The daily planning section includes up to eight pending decisions and open or failed tasks. It runs once in the three hours following quiet hours, starting at 08:00 local time if quiet hours are disabled.

A `save_document` proposal stores Markdown with the reply. Research results are saved on delivery. Messages carry document metadata. Fetch the body using `document.get` with the document ID in `id` or `GET /v1/chat/documents/{id}`.

### Prompts

Everything that waits for the owner is a [prompt](../contracts/client/v1/README.md#prompts): a question, an approval for a linked account, or a coding agent that waits in T3 Code. Each history page lists the open and the recently settled ones. `prompt.get` or `GET /v1/chat/prompts/<UUID>` opens one. `POST /v1/chat/prompts` decides, over HTTP only.

Questions live in PostgreSQL, approvals in the gateway. `prompt_receipts` remembers each decision before an approval leaves for the gateway. If the reply is lost, the client repeats the same command and finds out what happened. Nothing runs twice. The receipt has the decision’s fingerprint and outcome, never the arguments. See [the decision record](../docs/decisions/19-widgets.md#prompts).

### Commitments

A commitment is a specific outcome and one deadline. Pip can call `track_commitment` on owner input with a title, a future RFC 3339 timestamp or duration and an optional target. Without a target, a single linked project in Main Chat takes precedence. The agent can include both a connected service and a distinctive reference, such as a hotel name or an issue key. Personal deadlines require neither. An owner confirmation can use `resolve_commitment`. The client can send `complete_commitment`, `reschedule_commitment` with a future time, or `cancel_commitment`, with the ID and revision. Finish or cancel open commitments before archiving a topic.

Waiting creates no model requests. A normal connector check may consider up to two matches when a newer observation contains the reference and belongs to the original account. Completion requires a matching candidate ID, an exact supporting excerpt from the current event, a fresh snapshot and an unchanged commitment. A model may still misinterpret the evidence. Matching depends on source coverage, filters and the phrasing of the update.

The timer checks every 15 seconds and gives recent, matching in-flight events up to five minutes. If the outcome is still unknown, the assistant follows up once. It never concludes that a missing observation proves the expected action failed. Quiet hours and update limits defer the question to a brief. New evidence or owner edits withdraw a deferred question. No commitment sends a message to another person.

## Record changes

Use `records.list` with `view` set to `timeline`, `history`, `review` or `detail`. HTTP fallback uses `GET /v1/chat/records` with the same query parameters. Timeline and history require `topicId`. Review accepts an optional topic and otherwise spans all active projects. Detail needs only `id`. Fetch the next page with `after` set to the last item ID when `more` is true. Each page has up to 20 rows. Refresh on workspace version changes. Chat messages include stable record links. Original text is available on detail, and the file reference points to the original conversation.

Use the ordinary authenticated workspace change with record `target`, current `rev` and a new `commandId`. `file_record` takes either an existing project UUID in `status` or a new project name in `title`. `dismiss_record` leaves existing work unchanged. `confirm_record` accepts a pending interpretation. `refresh_record` recalculates a pending impact after an edit. `undo_record` reverses an eligible current change. `watch_record` uses an owner-supplied public question in `title`. All are owner-only. Retrying the identical command is safe. These operations do not grant any connector write permission.

## Attachments

The paperclip accepts one file up to 8 MiB, or up to six images of that size in one message. The Apple client sends an image preview and up to 8 KiB of recognized text, or up to 32 KiB of extracted text for other documents. It reads up to 64 PDF pages, using on-device recognition for pages with little or no text. Page breaks are form feeds. In a message with several images each image counts as a page, so a record cites the position of its image. If no PDF text is available the agent can see a preview of the first page. A preview without citable text cannot automatically alter a plan. The first frame of an animated image is used. DOCX extraction reads the main document. Unknown UTF-8 formats get a plain-text suffix on import. Unsupported binary files are rejected. The original stays on the server.

1. Use a fresh message UUID. Upload 64 KiB parts via `file.put`, with `id`, `chatId`, `topicId`, zero-based `part`, base64 `data` and optional `preview: true` for the separate model representation. Retries repeat the same parts. Staging does not publish history.
2. `chat.send` uses the same command UUID and a `file` object with `name`, `kind` (image, pdf, docx, text or meeting), original byte `size`, SHA-256 `digest` and optional `clipped` and image-only `recognized`. The server validates the original and commits it with the owner message. Duplicate commands return the original result. Further images of the same message go in `moreImages`, each with its own `id` for its parts. A file in a later message starts a new turn to keep its content paired with its prompt. Text can steer that turn.
3. `file.get` takes the same identifiers and part index. The Apple client verifies the digest after reassembly. HTTP fallback uses authenticated JSON POSTs to `/v1/chat/files/put` and `/v1/chat/files/get`. Chat history carries metadata only.
4. `link_file` is an owner-only workspace change. Send the file's message ID as target, its revision and an open task ID as status. Omit status to detach. A task can use one file from its own topic. Private inputs cannot be linked. Generated reports use the existing versioned document API. Exporting a PDF or Markdown copy takes place on the device.

### Hybrid meeting recap

The Mac transcribes the selected application and microphone on device. Keep on Mac does not queue a command. Explicitly sharing a reviewed transcript uses the attachment transport above with kind `meeting`, a .txt file, no preview and a short title as the message body. Never include raw audio. The server accepts at most 192 KiB of complete UTF-8 and 12,000 newlines per part. Later conversation turns wait separately. Meeting files cannot be linked to tasks.

The OpenAI recap turn uses the configured interactive provider with no search, tools, memory, extra conversations or connector lookups. The worker validates the result against numbered nonblank lines, quotes selected promises directly, and commits the summary and linked notes in the same transaction. Notes do not automatically follow project edits. Out-of-range references and invalid model output fail the turn. Retry the existing failed reply instead of re-uploading.

## Delivery feedback

Choose **Useful** to raise the relevance of similar events. **Include in morning brief** defers routine alerts. **Too frequent** allows one routine alert per rolling 24 hours for that subject and defers repeats. **Only if repeated** holds the first occurrence. Muting explicitly suppresses further events for the subject, even urgent ones. The scope is one provider account and one resource, watch or Gmail sender. Each signal is bound to an event and cannot authorize an action.

Two routine dismissals in 30 days can move similar alerts into the brief. Explicit rules and preferences override this behavior. Critical incidents, priority changes and explicit watches do not train this rule. In **Settings → Notifications**, reset the preference to clear that subject’s feedback. A changed preference revision rejects a stale edit.

Rate a notification with `rate_update` and a research result with `rate_research`. Use the event or run ID, the current rating revision and `status` of `helpful`, `dismissed` or `reset`. Explicit notification timing uses `notification_feedback`. Counts are scoped to the same connected account and subject, or the same research topic, over 30 days. Two negative research ratings with no useful rating or selected option can hold an optional review until the next brief. A deadline before that brief, a requested search or a scheduled check keeps its normal timing. A rating cannot approve an external action.

## Usage and cost

Use `usage.summary` with `days` equal to 1, 7 or 30. HTTP fallback uses `GET /v1/chat/usage?days=7`. The report starts at local midnight in the server’s configured zone and includes today. It aggregates all retained attempts in the period independently of the most recent Activity rows. Neither messages, provider accounts nor model inputs are returned.

- Calls include failed and uncertain attempts. Busy refusals are separate. Latencies are medians and the 95th percentile of returned attempts with samples. A first preview measures elapsed worker time to the first text prefix.
- A reported total alone cannot be priced. Detailed rows separate the cached portion from other input and report output separately. Screening through Decisions bills only input, so its output is zero. Screening from before this was recorded has no detail. Missing totals stay unknown.
- The quick web lookups of a turn count as one more call with their own model, because GPT-6.1 Terra costs less than the model of the turn. Older turns with a lookup have the model `mixed` and no price.
- Connector intake counts observations admitted after local filtering. Agent checks include retries and investigations. A screening batch can span sources, so screening appears separately. Useful ratings and dismissals are feedback on the intake cohort and can overlap outcomes. A cross-source finding is not automatically a useful alert.
- The estimate for initial calls avoided sums the extra observations in measured committed first-pass batches. It assumes one call per event otherwise. Historical attempts without a batch count contribute no estimated savings.
- Optional per-model prices in the Apple app stay on that device. Estimated cost uses uncached input, cached input and output rates per million tokens. Estimated cache savings compare with charging the same input at the full rate. These hypothetical values exclude cache writes, web searches and other fees and do not measure a subscription bill.

Your ChatGPT plan is not billed at these prices. Only calls and hosted screening use an API key and cost money there. The estimates apply OpenAI’s [public prices](https://developers.openai.com/api/docs/pricing) of 29 December 2026 per million tokens:

| Model | Input | Cached input | Output |
| --- | --- | --- | --- |
| GPT-6.3 Astra, GPT-6.2 Astra | US$8 | US$0.40 | US$40 |
| GPT-6.2 Sol | US$2 | US$0.10 | US$10 |
| GPT-6.1 Terra | US$1 | US$0.05 | US$5 |
| GPT-6 Luna | US$0.10 | US$0.01 | US$0.50, free in Decisions |

The priority tier costs twice as much. If only some calls have a price, the apps show the sum of those and say how many it covers. The price tables are in [chat/trace.go](../chat/trace.go), the web client’s `prices.ts` and the Apple app’s `UsageDashboard.swift`. Change all three together.

## Activity

Schema 038 adds `routing` and `investigations` with `attempts`, `reported`, `tokens`, `reads` and optional `medianMs` for the current server day. Each stage counts actual calls including retries, excluding admission refusals. `findings` counts accepted evidence sets for the day. Optional `comparison` compares current booking pairs in shadow mode. It is independent of the selected day. See [interpretation](findings.md#compare-the-two-checks).

Event details can include `stage`, `finding`, `revision`, `evidenceCount` and `evidenceSources`. Source labels are connector families. The owner’s review card can separately include a short `evidence` string when its records are current. No new action or approval method is required.

Activity reports `sources` with separate provider-read and connection health, and `calls` with model attempts, refused work, incomplete usage, recoveries, screening, notices and push attempts. Usage here measures reported tokens. An APNs acceptance cannot prove that the owner saw an alert.

On the authenticated chat socket, request a snapshot when Activity opens and after the workspace version changes. Use `GET /v1/chat/activity` if the socket is unavailable. Neither transport takes a cursor.

```json
{"id":"012b31a4-db09-45ce-9aec-4432c2aa0f9b","method":"activity.list","params":{}}
```

The result is a chat page with empty `messages` and a separate `activity` snapshot. A read leaves the chat cursor, drafts and read receipts alone.

- `items` contains up to 100 recent events, with running work first. Each event has an ID, a topic ID, a kind, a state and a timestamp. Decisions use the latest decision time and retain their request ID. A scheduled run has a single entry even when it calls the model. Silent checks distinguish a repeated result from no useful update.
- `waitingInputs` counts queued inputs. Several may steer one turn. `scheduleRuns` counts scheduled AI attempts. `connectorRuns` counts connector assessment attempts, including routing and investigation separately. `scheduledAI` and `connectorChecks` are false when the operator paused that work. The scheduled and connector counts reset at local midnight and include failed and silent attempts. `backgroundRuns` is their total. Plain reminders are free. The pendingWakes count shows queued observations. `updatesUsed` counts today's discretionary updates. Deferred Home Assistant events include the entity ID so the owner can dismiss the correct update. `day`, `timeZone` and `quiet` reflect the configured scheduler. The workspace also exposes `paused`.
- `tokens` sums the latest reported usage for each recorded turn started that day across all conversations. `reported` counts the contributing turns. Missing reports, abandoned attempts and past turns without telemetry are excluded. These numbers cannot be used for billing.
- `durationMs` measures the time from claim to the terminal transition. When present, `details.firstPreviewMs` measures dispatch to the first preview received by the worker. Optional details include `role`, `effort`, `tier`, `memorySearches`, `memoryReads`, the model, token counts, accepted updates, tool names, MCP read and search counts, and a short outcome code. Cached input is part of input.
- The projection omits prompts, responses, tool arguments, provider errors and draft contents. The app resolves titles from the existing workspace. Use Activity for individual turn timing and [backend monitoring](metrics.md) for aggregate outcomes. Service logs omit attempt IDs.

The timing fields `setupMs` and `firstEventMs` distinguish setup from initial model activity. The production agent sends phases only, so `firstPreviewMs` is normally absent. It records a text frame in transport fixtures. Optional `stoppedAt` and `providerRetries` describe an interrupted turn. `contextReads` counts attempts to retrieve older evidence. Activity never includes the search terms or the retrieved passages.

### Owner memory

See [Markdown checkouts](profiles.md) for profile editing, conflict handling and Undo.

See [lookup and withdrawal semantics](../docs/memory.md). A scoped history request for a topic also returns `topicMemory` with its own `book` and `version`. Workspace topics expose `memoryVersion`. To mutate that notebook, supply `topicId` in addition to the Main Chat `chatId` and use the topic’s version. An omitted `topicId` selects the global notebook. Archived notebooks permit edits and forgetting. A successful scoped edit returns `topicMemory`.

History pages include `memory` with a monotonic `version` and an ordered array of `notes`. Each note has an `id`, `body` and `after` sequence boundary. Keep the latest version even when paging older messages. A change triggers the same `changed` event as a message, including for devices whose message cursor is already current.

```json
{"id":"4ddb27f9-1885-49e9-b368-9fa904bc1866","method":"memory.change","params":{"chatId":"09c29c74-ce90-443d-a127-5c49f587738a","version":1,"action":"add","id":"4481e1c3-e014-47b6-93ac-7f25262e723b","body":"I prefer direct trains."}}
```

Use a new lower-case note UUID for `add`, the existing UUID for `edit` or `forget`, and omit `body` for `forget`. The response is a page with no messages and the updated snapshot. On transport failure only, POST the same params to `/v1/chat/memory` as JSON. Stale versions yield `memory_changed` and duplicate text yields `memory_duplicate` (409). Invalid changes and capacity limits yield `invalid_memory` and `memory_full` (422). A different chat ID rejects mutations (412). See [memory behavior and privacy](../docs/memory.md) before rolling out migration 003 with the updated chat and agent containers.

### Reply progress

The socket also sends progress while a message is running. Each frame replaces the previous phase for its reply. Text stays empty until a completed message is available through history.

~~~json
{"event":"chat.preview","replyTo":"61e54451-7ee7-48b4-b3ce-e3ce07d81e7f","text":"","phase":"reading","activity":"calendar"}
{"event":"chat.preview","replyTo":"61e54451-7ee7-48b4-b3ce-e3ce07d81e7f","text":"","phase":"writing"}
{"event":"chat.preview.clear"}
~~~

Clear one reply when its frame omits the phase. Clear all progress on disconnect or a chat.preview.clear event. A reconnect can deliver the current phase before the first history page. Refresh history on a changed event for the completed reply.

Run `docker compose run --rm --no-deps worker verify-agent` to check one synthetic turn without writing to chat. This uses model quota. The agent withholds provisional text, so zero text updates is expected.

### Current v1 transports

- `GET /v1/chat` returns a page with `chatId`, `messages`, `more` and `mode`. The default is the latest 50 messages. Set `limit` from 1 to 100. Use either `before` or `after` with an exclusive sequence number. Responses are oldest first. Sequence numbers can have gaps. Use workspace history and apply replyChanges by revision to catch status changes.
- `POST /v1/chat` accepts JSON with `commandId` (UUID), `body` (nonblank text up to 16,384 UTF-8 bytes), optional `topicId` and optional [file metadata](#attachments). Supply `If-Match: "<chatId>:<mode>"` with quotes, using values from GET. A successful send returns a page containing the committed owner message. A duplicate with the same command ID, destination, text and file returns the original message in its current state. A reused ID with different content or destination returns 409. Changed chat or mode returns 412 and missing precondition returns 428.
- Send `X-Waddleby-Contract: v1` on authenticated HTTP requests and WebSocket upgrades. Rebuild and deploy both sides together. A missing or different contract returns HTTP 412.
- Each message carries `id`, `seq`, `author`, `body` and UTC `createdAt`. New owner messages are queued, running, completed or failed. Older history can contain the inert state `stored`. Assistant messages reference the owner message through `replyTo`. Only finalized replies are published.

## Live chat behavior

The foreground workspace synchronizes chat, tasks, requests, topics and memory over the socket across tabs. The client reconnects after 40 seconds without a frame. If the connection fails or a request times out, it falls back to HTTP for sends, history, workspace changes, memory edits, file transfers and usage reports and periodically retries the socket with backoff. A send whose acknowledgement was lost can safely retry on either transport using its original command ID. On Mac, open **Settings → Server** and hover over the Main Chat status to see the active transport. The worker also wakes on new sends. This assumes one chat service per installation. Subscribers and the worker share an in-process change signal.

**Sending** is local. **Delivered** confirms a committed request. Still dots indicate a queued request and pulsing dots indicate work in progress. **Read** confirms completion, with the time taken from the saved assistant reply. This is a proxy for when the assistant processed the message. The app keeps the latest read and delivery markers, while failure labels stay attached to their messages.

## Verification and scope

Run `./deploy/chat-test.sh` against a disposable project. It checks concurrent retries, conflict handling, cursor paging, restart, queue ordering, expired claims, and exclusion of legacy private messages from model context. It checks live notifications for new messages, claims, replies and expired jobs. It exercises HTTP retry after dropping a socket acknowledgement. On macOS it also verifies two Swift clients can send, page, handle rejections and catch up after disconnect with zero HTTP API calls. Run `sh test-server-chat.sh` to verify HTTP fallback and receipt state without Docker. Run `go test -race ./...` for protocol tests with a synthetic child. These tests use no ChatGPT account.

This is an early single-owner deployment. Connector approvals support optional APNs alerts. The [Home Assistant connector](homeassistant.md) is opt-in. Per-device pairing and production hardening remain planned. The database keeps the full history even though individual model turns use a bounded window.

### For You and living documents

Use `following` for the owner's update setting, `updating` for pending work, `checked` for the last successful review and `outdated` for work that needs review. `document.get` returns the requested edition with its own `source`, supporting `sourceId` where available and `links` extracted from that edition. A check with no change can advance the checked time without creating a new version. A background edit changes the original document in place without sending the owner a separate message.

The workspace includes published highlights for the last seven days (up to 40) alongside existing request and schedule records. During the 18:00 hour a digest can combine today's completed tasks with tomorrow's commitments. Quiet hours, paused automation and Quiet initiative suppress the evening digest. Push routes use a chat ID plus a request ID or topic and message IDs. The server supplies content after the client refreshes.

Connector checks consider account-scoped activity over 30 days. Recurring updates can suggest a rule after three occurrences. Explicit preferences take precedence. Google mail groups observations by sender. Past approvals never grant permission for the next action.

A public research request may include two to four distinct `parts`. They become the first questions of the research team. Each part plus synthesis counts as a scheduled attempt. Cancelling the schedule stops the group. Results can be partial.

`save_document` with a listed `target` replaces the whole document at the revision captured by the turn. Only the current conversation's recent documents that fit in context are available to edit. Message links open the latest edition. Fetch an older version via `document.get` with a positive integer `rev` or the HTTP fallback `?rev=2`. Restore using `restore_document` with the document ID in `target`, current revision in `rev` and old revision in `restore`. A concurrent update rejects a stale restore. History remains intact.
