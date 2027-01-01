# How Waddleby decides what deserves attention

The investigation pipeline started in schema 038. [Upgrade all roles and the Apple clients together](README.md#upgrading-to-081). PostgreSQL owns source progress, reviews and outcomes. NATS carries requests and updates. JetStream holds accepted events and short-lived answers for recovery. This design keeps the existing Go processes and the single active conversation turn per topic.

## Start with observation

| Worker setting | Default | Effect |
| --- | --- | --- |
| `WADDLEBY_TRIAGE_MODE` | `local` | Group routine changes locally. Optional `shadow` asks the scorer for votes without suppressing work. Only explicit `filter` applies them. It never sees doors, locks, alarms and hazard sensors, which always go to Wren. |
| `WADDLEBY_TRIAGE_CONFIDENCE` | `0.99` | How sure the scorer must be before `filter` drops an event. See [the limit](#choose-the-confidence-limit). |
| `WADDLEBY_CONNECTOR_CHECKS` | `true` | Automatic connector checks. Set `false` to pause them. |
| `WADDLEBY_SCHEDULED_AI` | `true` | Scheduled AI work, controlled separately. |

Bookings are compared on the server only, for the report in Activity. Ordinary checks continue, so the assistant may still discuss a message. Scorer shadow mode uses a separate, optional remote service. Read the [data and billing implications](connectors.md#optional-decisions-service) before enabling it. Changing it needs a worker restart.

## What never needs a check

Some updates are dropped on arrival, because a fact shows that they are nothing new. No model sees them, and they never start a check for others. Activity lists them as routine.

| Update | When it is dropped |
| --- | --- |
| Your own pull request or issue | GitHub says that you closed or merged it yourself, at most two minutes before the notification, and nobody commented afterwards. The gateway looks this up with **Issue read**. If you block that read, or GitHub gives no answer, Pip checks the update as usual |
| A lamp switched on, off or dimmed | Always, unless Home Assistant says that nobody is home |
| A Slack conversation between other people | Slack would not notify you either, and it names none of your people or projects |

An update you asked about is always checked: a watch, a delivery rule, a priority contact, something you wait for, a linked project, or a kind you marked as helpful or missed.

An approval, a failed merge queue or a merge by somebody else is never dropped. Pip no longer learns of your own merges by itself, so it will not connect one to an open issue unless the two are linked.

The rules are in [fixed_rules.go](../chat/fixed_rules.go).

## How long an update waits

Every check costs a model turn, so updates wait for others. Fixed rules decide how long, never a model.

| Class | Wait | What belongs to it |
| --- | --- | --- |
| Immediate | None | Critical home events such as smoke, water or an alarm system, and [watches](homeassistant.md) you set up, for example on a lock |
| Direct | 20 seconds after the last message of the conversation, at most one minute | Someone wrote to you: a direct message, a mention, a reply to you or mail from a person. Also a GitHub review request, assignment or security alert, an appointment within 24 hours, a train you follow, a storm warning, a priority contact and anything you wait for as a commitment |
| Doors, windows and locks | Up to 3 minutes | Ordinary changes of a door, window, lock or cover. Alarms are immediate |
| Everything else | Up to 15 minutes | Newsletters and automated mail, builds, threads and group messages that don't mention you, reactions, edits in Linear, Drive and Notion, finished T3 Code threads, ordinary home changes |

- **Unsure means direct.** A service or a kind of notification that Pip doesn't know never gets the long wait.
- **Mail** counts as automated if its headers say so (`List-Id`, `List-Unsubscribe`, `Precedence`, `Auto-Submitted`) or the sender is an address like `no-reply@`. The headers stay in the gateway. An outage alert by mail is automated too. If 15 minutes are too long, ask Pip in chat to treat that sender as a priority.
- **A direct message takes along** whatever waits from the same account. 24 waiting updates start a check at once.
- **A brief is a deadline.** Five minutes before the morning brief, a brief you planned or a delivery of work updates, the long waits shrink to 20 seconds. Otherwise an update would miss it and arrive with the next one.
- Updates wait in PostgreSQL, so a restart neither loses them nor starts the wait again. While [ChatGPT gives no answer](plan.md#when-chatgpt-gives-no-answer), they wait for that instead.

The times are constants in [waiting.go](../chat/waiting.go).

## What Pip can investigate

Suppose an email says a photographer confirmed Wednesday while the calendar still says Thursday. No common reference is required for Pip to notice. It can also connect a merged pull request to an open issue. The assistant judges whether those facts belong together and whether they change a decision. The worker enforces which records can be read, and when a notification can go out.

1. **Collect.** The existing connector filters, debounce, local watches, grouping and optional [scorer](connectors.md#optional-decisions-service) still run first. Critical signals bypass grouping and go directly to an individual assessment. The normal pause, source preferences and capacity checks still apply.
2. **Route.** Up to twelve eligible changes from one account share a Wren check. The prompt includes local time, preferences, feedback and active topic goals. Wren may look up delivery preferences and forward a change to an eligible worker. It has no action tools. Pip can ignore a change, retain short context for that resource, forward a note, defer it, request attention or ask for more evidence. A forwarding decision can steer a running topic without a second conversation turn or a push. Temporary context expires after 24 hours and does not add an owner memory.
3. **Check the evidence.** Only escalated items return to the queue for Kite. See [model discovery and defaults](agents.md). Kite can use `search_evidence` and scoped delivery memory over NATS. The worker searches local snapshots. The investigator cannot browse, run shell commands, call MCP, approve an action or request another investigation. Each attempt permits twelve focused lookups returning up to eight records per page. A short result list is incomplete evidence.
4. **Record.** A finding links the source observation with one to six distinct records actually returned in that investigation. Pip can identify a conflict, opportunity, update, resolution or uncertain match. The worker verifies the returned references, account, revisions and freshness. Reversing the same evidence does not create a second finding. A changed version of the same set advances its revision. A finding can never change anything.
5. **Deliver.** Policy applies after assessment. Useful routine news can wait for a brief. Only credible immediate danger or irreversible loss qualifies for urgent delivery. Pausing, muting or changing relevant evidence can prevent delivery. A deferred suggestion is checked again when released. If a booking is cancelled overnight, the stale suggestion should disappear before breakfast.
6. **Suggest.** The finding can include suggested wording for a reply or a comment. It arrives as text in the message. To send it, ask Pip, and approve the exact change like any other. A background check cannot prepare one.

### What the model can see

The worker offers fresh, eligible snippets from Google, GitHub, Linear and Notion, the short summaries from SBB, weather, maps and public holidays, and limited Home Assistant context. The home scope includes `zone.home` and supported devices whose current version reached the event stream within the last day. Excluded and muted records are filtered. Muting a source withdraws matching deferred findings, even when another connector triggered the investigation. Unmuting does not revive them. A connector that pushes updates must have reported in the last minute and its provider read must be less than five minutes old. A failed latest read blocks that snapshot.

Accounts connected through the gateway are read on a schedule and send no heartbeat. Their last result stays current until the next check of that service is two minutes overdue or three checks in a row have failed. Turning a service off withdraws its results at once. The same rule decides whether an assessed event can still reach the owner. For Gmail the worker keeps the sender and subject of up to 50 recent messages per account, so a later change can be compared with them.

The first stage also receives the names of sources that a follow-up could check, without their contents, and the earlier text of a changed item. The earlier text is cleared once the event is assessed.

The investigator cannot search chat.

Both stages send their prompt and returned excerpts to the configured inference provider. Local grouping does not mean local inference. Activity receives counts and source names. The database retains observation references and revisions, and the owner's chat, brief and review can contain private text. Protect the database, backups and JetStream volume accordingly.

## Compare the two checks

The model gets no hint from the local booking comparison, and the comparison never tells you anything by itself. The model’s own result can still reach you.

Open **Activity → How updates were checked**. Quick checks and investigations show today's calls, median completion time and reported tokens separately. A twelve-item batch followed by an investigation of one item uses two requests. Definite admission refusals are excluded. Missing token counts are unknown. The search count measures reads inside investigations.

**Current booking conflicts** compares current exact-reference pairs. It groups disagreements by which check flagged the pair and separates observations still awaiting assessment. Pairs without a reference and findings based on additional evidence fall outside this exact comparison. The comparison is a diagnostic sample, not a measure of accuracy. Inspect the original records to label disagreements and missed cases before changing the comparator or model settings.

For a live evaluation, include unrelated bookings, corrections, cancellations and repeated changes among the examples.

## Learn when an update is worth it

Every assessment also estimates how likely you want to hear about the update before the next brief, from 0 to 100. The estimate changes nothing by itself. It is compared with how you reacted to earlier updates of the same account.

**Reactions that count.** Ratings of a received update, updates marked as missed, and answers to the weekly question, all from the last 90 days. At least ten reactions are needed, with three of each kind. A missed update weighs as much as two needless ones.

**The weekly question.** Pip keeps a one-line summary of up to twenty updates it stayed quiet about although it was unsure. Once a week, between 10:00 and 20:00, it asks in Main Chat which of up to three it should have mentioned. There is no push. An answer teaches the threshold and starts no model turn. If you leave the question open, it disappears after a week and the next one waits four weeks. The summaries are cleared with your answer or after a week. The question itself stays in the chat like any message. Turning off **Learn my routine** stops it.

**Try it first.** Set `WADDLEBY_UPDATE_TIMING` on the worker.

| Value | Effect |
| --- | --- |
| `observe` (default) | Record what the threshold would change. Delivery stays as it is. |
| `adaptive` | Move a notice below the threshold to the next brief. Send a brief item above it right away, within quiet hours and work hours. |
| `off` | Record nothing. The weekly question still appears. |

The Decision Lab response reports the trial under `timing`. `holdWrong` counts updates it would have held although you wanted them. Keep `observe` until you have rated some changes and few of them are wrong. Current clients do not show these numbers yet, so read them from `GET /v1/chat/lab`.

The threshold never applies to urgent, critical, important or watched updates, tracked commitments, verified findings or anything with a delivery rule or preference. It never turns a silent decision into a message.

## Updates during a conversation

A timely update can arrive while Pip is writing a reply or waiting for an answer. The assessment says what it may do then.

| Action | Effect | Example |
| --- | --- | --- |
| `interrupt` | Appears at once with a push. The running turn reads it too, so the reply does not rest on the old fact. | The platform changes shortly before departure |
| `queue` | Waits for the exchange to end. The worker looks again every five minutes. | A colleague moved next week's review |
| `note` | Appears without a push. The next turn sees it. | The hotel confirmed the late arrival you just asked about |

Everything unclear is queued. So is a report that arrives late. A note also waits while a question is open, so that it does not push the question out of view. Only the model that assessed the update can choose, never the [scorer](connectors.md#optional-decisions-service), and it cannot see the conversation. The running turn gets the summary as data, never as an instruction.

This changes only updates that would otherwise wait. Quiet hours, work hours, delivery rules, preferences and pauses apply first. Urgent and important updates do not wait for the exchange, as before.

The Decision Lab response counts the actions under `busy`. `interruptWrong` counts interruptions you rated as less useful.

## What may ring at night

An assessment can mark an alert with `immediate_safety` or `irreversible_loss`. The worker decides what the mark is worth, not the model.

| Source | `immediate_safety` | `irreversible_loss` |
| --- | --- | --- |
| A shared home device with a fixed state, such as a lock, door, cover, alarm system or hazard sensor | Rings, even if the model chose a normal notice | Rings if urgent |
| A sensor that reports a hazard as a number: smoke, gas, carbon monoxide or a water level, or at least 60 °C (140 °F) | Rings, for up to six hours after the reading | Rings if urgent, for any temperature |
| Mail from a [known sender](#who-is-a-known-sender) | Waits | Rings if urgent |
| SBB and weather | Waits | Rings if urgent |
| Everything else: other mail, messages, code, calendar, and home sensors that show text or other numbers | Waits | Waits |

An alarm of a smoke, gas, carbon monoxide or water sensor, a siren or an alarm system always rings. The model only writes its text.

What waits comes with the next brief. By day an urgent one still arrives at once and counts as important: it skips work hours and an ongoing exchange, but not the quiet hours of a phone.

- **Recovered devices.** A door that was shut again still rings. If it has been back in its normal state and the event is over 15 minutes old, it is a normal notice. A new battery level is no recovery. A door that was opened and shut before its check reports both.
- **Break-ins.** An armed alarm system that starts its entry delay rings if nobody disarms it within four minutes, whatever the model thinks of it. The text names the door or window that opened around then. This also works if the system or its power fails meanwhile. Each system or partition counts on its own. If one is disarmed, someone came home, and neither it nor a door that opened from two minutes before the delay until then rings. A false alarm is unlikely, not impossible, for example with a longer delay. A phone or person at home is no proof, because its record does not tell an arrival from someone who sleeps there.
- **Repeats.** Several devices in one check ring once. The same danger on the same device rings again after 15 minutes, then after 30, then every hour, counted over 12 hours. Hazard sensors, sirens and alarm systems that go off ring for each new danger, at most every 15 minutes. Another state or another kind of danger starts fresh. Every alert appears in Main Chat.
- **Muting and pausing Pip** hold these alerts too. [Login codes](connectors.md) follow their own setting.
- **No outside text beside a device.** A home device is checked without mail, messages and sensors that show text. Its check sees when Pip interrupted the owner today, but not with what. At night Kite compares it only with other devices. By day Kite may also search mail and calendar.

A changed door or lock reaches a check after a few minutes, a plain number after up to six hours. Use a sensor with a [hazard class](homeassistant.md#live-changes-and-gaps) for anything dangerous, and keep independent alarms.

### Who is a known sender?

Only a mail that would ring at night is looked up, and only after it was checked without any other mail beside it. The gateway reads the headers of this one mail and searches Gmail for its one address. It answers yes or no and stores nothing. This uses the read access Pip already has. Both must hold:

1. **Gmail confirmed the address.** DMARC and a DKIM signature of the same organization pass in Gmail’s own `Authentication-Results`. The display name never counts. A reply, also an automatic one, a forward, a mailing list or an answer address elsewhere does not count either, because the words can be a stranger’s. The envelope address must be a plain one, because Gmail repeats it in its result.
2. **The owner knows exactly this address.** They wrote to it before, not counting automatic answers, or confirmed mail from it arrived at least seven days earlier, by Gmail’s clock. One night would only stop a sender in a hurry, and a week leaves time to notice and mute a stranger. Spam and trash do not count.

Another address of the same company is not known. Strangers can also have an address at mail providers, shops and help desks, and no list names all of them. If Gmail gives no answer, the mail is tried once more and then waits.

Slack, Discord, GitHub, Linear, Notion and calendar invitations have no such proof, so they never ring at night. A platform that puts a stranger’s words into its own subject line remains a gap.

## What survives a crash

1. A polling sidecar asks the worker for the checkpoint for its authenticated account. On an unfinished read, it republishes the outstanding manifest from the stored snapshot with the same observation IDs.
2. The sidecar collects the provider pages into one logical read. It supplies the previous and proposed cursors, read start, pinned inventory, expected changes and filter count. The worker commits the snapshot and manifest before the sidecar publishes any change. A crash during provider pagination restarts from the last committed cursor.
3. Critical and routine events have separate JetStream paths. Broker acceptance lets a sender release its local copy. SQL records admission or an explicit exclusion. The worker advances the cursor only after every expected change has a disposition. A duplicate ID or the same resource revision can satisfy the same entry. A retired account cannot deliver work into the replacement account.
4. An inference attempt gets an ID before dispatch. On startup, the worker looks up unfinished final results in JetStream while their three-minute lease is valid. It reconstructs the original prompt, checks the input fingerprint, active lease and ordered corrections, then commits once. A partial research branch, missing result or stale evidence cannot stand in for a final answer. Recovery does not replay provider writes.
5. The worker checks notice eligibility again at brief release and push dispatch. A notice can be deferred, withdrawn or sent without repeating its assessment. The push service's response is recorded separately from the decision to interrupt.

## How complete was the read?

| Source | Coverage | Where a gap can remain |
| --- | --- | --- |
| Gmail | Up to 50 recent inbox items on first read, then all pages of [mailbox history](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.history/list). | Expired history (404) triggers a fresh baseline with a recorded gap. An inbox-only feed cannot cover every label. |
| Primary Calendar | One month of upcoming events, [incremental sync](https://developers.google.com/workspace/calendar/api/guides/sync) and a daily horizon refresh. | An expired sync token (410) resets the window. Calendar coverage cannot prove free time. |
| [Drive](https://developers.google.com/workspace/drive/api/reference/rest/v3/files/list) | 50 recent file titles initially, then pages ordered by modification. | Partial searches, access changes and missing deletions can hide history. |
| [GitHub](https://docs.github.com/en/rest/issues/issues#list-repository-issues), [Linear](https://linear.app/developers/pagination), [Notion](https://developers.notion.com/reference/post-search) | Ten recent items initially. Follow later pages to one minute before the previous read, keeping the newest version of overlapping items. | Search lag and changing pages can conceal edits. A repeated cursor, provider-reported partial search or exhausted 30-second paging window marks the read incomplete. |
| [Home Assistant](homeassistant.md) | Live changes, history and local watches for the devices the owner shares. After a disconnect the gateway reads up to 24 hours of history. | A device without recorder history can lose changes during a disconnect. Activity shows the gap. Keep independent safety alarms. |

A partial listing keeps the last complete search boundary for the next poll. Later pages still require the same connector identity.

Activity separates last contact, last provider read and recorded gaps. A heartbeat cannot refresh evidence. An explicit gap is a warning about observed loss of coverage. A zero gap count cannot prove completeness. A cursor reset never repairs the missing interval.

## Walk through a studio booking

Use an isolated fixture or a read-only account before considering write access.

1. Add a primary calendar occurrence with `Booking #ABC42` on 4 March. Supply an inbox confirmation with the same reference for 3 March. Either arrival order should yield one conflict. An event for `Booking #ABC43` at the same studio is independent.
2. The key is the account and explicit reference. The local parser recognizes English reservation phrases, ISO dates and named months. A cancellation policy alone does not retract a confirmation. Some messages, including attachments, may lack enough information for an automatic comparison. The member list records exact resource IDs and versions. Each membership or version change advances the generation. Two live confirmations, multiple matching calendar entries or an unresolved date require clarification. A withdrawal supersedes the conflict even when the original email and calendar item are unchanged.
3. Inspect the aggregate comparison states below. The comparison asks nothing, but a check by the assistant can.

## Inspect without returning message content

In Activity, **Processing and delivery** counts a returned response even when it is too stale to commit. Repeat attempts count later requests of the same kind for a job, excluding parallel research branches. One brief containing several items counts as one released update. APNs can accept a notification for each device. Acceptance cannot tell us whether a person saw it.

Run these read-only queries against the deployment database as an authorized operator. The first query reports progress without exposing cursors. The second checks the booking comparison. The remaining queries count work, notice policy and push transport separately. Use the same time interval when comparing runs.

```sql
SELECT a.id, a.read_at, a.seen_at, a.gaps, a.last_gap, s.status,
       jsonb_array_length(s.expected) AS waiting, s.filtered
FROM assistant.connector_accounts a
LEFT JOIN assistant.connector_sync s ON (s.connector,s.account)=(a.id,a.account)
ORDER BY a.id;

SELECT mode, state, count(*) FROM assistant.booking_findings GROUP BY mode, state;

SELECT kind, outcome, disposition, count(*) AS attempts,
       count(*) FILTER (WHERE recovered) AS recovered,
       count(metrics->>'tokens') AS metered,
       sum((metrics->>'tokens')::bigint) AS reported_tokens
FROM assistant.inference_attempts
WHERE started_at >= now() - interval '24 hours'
GROUP BY kind, outcome, disposition;

SELECT kind, outcome, reason, count(*), count(released_at) AS released
FROM assistant.notice_decisions WHERE decided_at >= now() - interval '24 hours'
GROUP BY kind, outcome, reason;

SELECT outcome, count(*) FROM assistant.push_attempts
WHERE started_at >= now() - interval '24 hours' GROUP BY outcome;
```

## Choose the confidence limit

The limit applies to the combined probability that an event can be ignored, remembered or left for the brief. The provider’s own confidence covers a single choice only. An event split between ignore and digest looks unsure there, although both keep it quiet.

A model behind a [chat completions endpoint](connectors.md#another-provider-or-your-own-server) reports no probability. The limit does not apply to it, and `limits` leaves it out. In the report, `scorer` compares its votes with what the agent decided.

OpenAI recommends setting the limit from your own examples.

1. Run `WADDLEBY_TRIAGE_MODE=shadow` for a week or more. Every event still goes to the agent, and its result shows whether the vote was right.
2. Read `limits` from `GET /v1/chat/lab?days=30`. Each entry shows how many events that limit would have dropped. `risks` counts the ones that turned out useful. `unverified` counts the ones nobody assessed, which includes everything `filter` already dropped.
3. Take the lowest limit without risks and set `WADDLEBY_TRIAGE_CONFIDENCE`. Keep 0.99 with fewer than about a hundred dropped events, since a rare mistake would not show up yet.

Filter mode works too, but then nobody checks the dropped events and they count as `unverified`. Mark a missed one in the Decision Lab.

Repeat this after changing the Decisions model. A different model scores differently, and the report does not separate them.

## Decide whether to enable filtering

These scripted results come from two fixed batches of twelve routine observations. Only one batch has a useful item. They cannot establish the accuracy or price of a real scorer.

| Same 24 observations | Full checks | Scoring attempts | Useful finding retained |
| --- | ---: | ---: | --- |
| Local grouping | 2 | 0 | Yes |
| Shadow | 2 | 1 | Yes |
| Perfect filter in the fixture | 1 | 1 | Yes |
| Scorer timeout | 2 | 1 uncertain | Yes |
| Incorrect suppression | 0 | 1 | No |

Removing 23 observations saves only one full check. On the single twelve-item batch the ideal filter still needs one full check and adds a scoring call. Count actual reported input, output and cached tokens for both services, rejected work, retries, missing usage and time to a useful result. Unknown usage is never zero cost by assumption. Keep local grouping until repeatable comparisons on the same workload show lower total cost, equal useful findings and no critical delay. The implementation never enables filtering automatically.
