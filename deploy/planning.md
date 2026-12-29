# Event review, routines and task plans

Upgrade the database through **076** and deploy the API, worker, agent, enabled connectors and Apple client together. The existing PostgreSQL database is authoritative. These features use the existing NATS subjects, JetStream intake and scheduled runner. They require no additional service or provider account.

## What reaches the model

A connector decides which changes to publish. For Home Assistant, the gateway groups nearby changes of the shared devices, preserves sensor ranges and suppresses ordinary lights that return to their starting state. A priority or critical event does not wait for the pattern learner. A critical event goes directly to assessment. Neither a high priority nor an unusual reading grants permission or forces a notification.

The worker learns familiar readings locally. It handles a familiar eligible reading silently and forwards a deviation or a recheck for assessment. This is independent of the optional external scorer. To evaluate that one, set its behavior to **Compare only**. The live scorer can still incur costs and transmit event data. Opening the lab does neither.

Only typed Home Assistant temperature (°C or °F), humidity (%), illuminance (lx) and ordinary binary light changes qualify. Each account, entity and six-hour local period has its own history. On and off have separate histories. Mixed units, unsupported telemetry and diagnostic changes cannot train a normal range from prose. The worker uses the full interval, including its high and low readings. It considers unusually frequent changes separately.

Five silent model decisions spanning at least 24 hours are required before local filtering. A local prediction never teaches itself. The next eligible sample after a day without confirmation is reassessed. A seven-day gap, a unit change or a new global memory revision restarts learning. An actionable decision clears the corresponding baseline. A rule, preference, relationship, active home routine, matching commitment or recent missed-update flag takes precedence. An explicit mute still wins at delivery.

Wren receives a short, read-only classifier prompt. The worker groups changes from one source and account, preferring shared Home Assistant context and intake windows. Up to 24 items fit a routing batch, subject to the byte limit. A critical incident is assessed separately. An investigation can read scoped evidence. Neither stage gets general write tools.

## Check a decision

Open **Activity → Decision Lab**, on the web under **Settings → Activity**, choose 24 hours, 7 days or 30 days, and expand an item. Compare updates kept, remaining intake groups, possible misses and unverified outcomes. To flag a missed update, use **Pip missed this** on an eligible subject. Similar future changes bypass filtering for 30 days on this account. Undo removes that mark. A flag cannot replay a previous event, notify the owner immediately or change a device.

The comparison uses recorded outcomes and the decisions available for those same observations. It cannot see changes discarded inside the provider or connector. A skipped case without a model verdict is unverified. Groups approximate work and do not predict billable calls. Input, instruction and tool sizes are bytes submitted by the client. Reported tokens and latency are from actual attempts. The screen does not estimate hypothetical savings or mark missing token totals as zero.

The native client uses `lab.review` over the authenticated WebSocket, with `GET /v1/chat/lab?days=7` as fallback. Pages have up to 30 items. Use the returned `next` ID as `before`. The first page also returns `since`, `misses` with the newest 100 possible misses of the scorer, and `modes` with the first and last request in Compare only (`shadow`) and in filtering (`filter`). Two modes in one period cannot be told apart in the counts. Review is a read-only snapshot. The two explicit feedback actions use the ordinary idempotent work command path.

## Link people, places and projects

In **Memory**, choose Global or a topic, then **People, Places & Projects**. Add the same place name for a lamp and thermometer, or tie a booking reference or sender to a trip. Use the literal reference and choose its account. Ask “What’s the temperature in the study?” to check a room alias. A topic relationship stays in that topic. A global relationship can help with a relevant request in another topic.

The model can propose `link_context` during a direct owner turn. It must ground the name and reference in that turn. For a Home Assistant device it uses an actual entity from a scoped lookup. Incoming events cannot edit relationships. An association can help route a change but conveys no access rights. Replacing a connector account makes the old account’s links inactive. Forget links independently of notes. Previously delivered messages are unchanged.

## Describe a home routine

In **Tasks → Home Routines**, choose **Describe a routine**. Waddleby prepares a draft and opens Chat. Review and send it. A draft or attachment already in Main Chat is preserved. For example, “When I leave, tell me if any window has been open for ten minutes. Skip it if someone is still home.”

Pip looks up the actual device IDs and proposes `create_watch`. The backend validates the predicates and entity list. A local routine can use all or any conditions, a hold duration, an entering transition, required conditions, exceptions, a local time window including overnight, weekdays or weekends, an expiry and a cooldown. An overnight window belongs to its starting day. Home Assistant must actually supply usable person and occupancy readings for a departure rule.

The worker times each condition separately. Two windows open for five minutes each do not count as one open for ten. A gap resets the hold. A transition requires a known previous state. A missing exception reading prevents a positive match. The final home count in the same snapshot resolves separately reported departure and occupancy changes. A local match needs no inference. An optional relevance question asks the agent to decide only whether the match merits attention. Old or superseded matches cannot deliver a late alert. A routine has no authority to control a device.

## Plan work across topics

Open an existing task in **Tasks** and choose **Add a Plan**. Select prerequisites from tasks or commitments, choose a deadline if useful, then choose what happens when ready. Main Chat supports manual plans. Automatic checks belong to a topic.

| Choice | When every prerequisite is complete |
| --- | --- |
| Wait for me | Show the task as ready. No model check. A manual task can have a deadline alone. |
| Prepare a reply | Use that topic’s context for a text deliverable. No web search or connector calls. |
| Research the web | Give the researcher the date and a standalone public brief of up to 240 characters. Keep personal information out of it. |

For example, in Main Chat ask Pip to link “Confirm leave” in a time-off project to “Compare direct flights” in Japan. Have a hotel comparison wait for those flights. Give each public step its own dates and route. Across topics only completion and revision information unlock a step. Research never substitutes a private result into a query. When essential details are missing, keep a manual milestone and update the brief when the details arrive.

The `plan_task` action can use IDs from the visible workspace or exact titles of tasks created in this turn. Each task may have up to 12 distinct prerequisites. Cycles are rejected. Waiting consumes no model budget. The worker checks ready plans every 15 seconds, favors earlier deadlines and schedules at most one step per topic at once. Quiet initiative, a global pause and `WADDLEBY_SCHEDULED_AI=false` prevent new automatic work. The ordinary scheduled concurrency, conversation lease, quiet hours and delivery rules apply. A deadline is a cutoff for automatic work, not an alarm. Use a reminder for an alert at a fixed time.

Only a delivered result completes a planned deliverable. A quiet-hours result waits for the brief. Reopening a dependency or changing a plan invalidates outstanding results. A stopped, failed or empty check stays visible for review and does not retry in a loop. Reopening or renaming the task removes its old plan. Review and save a new plan to restart work. Completing a task in Waddleby cannot send a message, make a booking or change an external service. Every enabled external mutation requires its own exact approval.

## Start work from a change

In a project, try “Watch the direct Zurich to Tokyo fare for one adult on 12 April 2027. If it drops below CHF 900 including fees, compare hotels near Tokyo Station from 12 to 14 April. Keep the itinerary up to date. Don’t book anything.”

Open **Tasks → Add a Plan → Start after**. Choose an active public monitor or Home Assistant routine, or an observed GitHub, Linear or Notion item. The item trigger means the next change to that exact item. The event condition and any task dependencies must all be satisfied. Saving a plan waits for a new observation. A past match or an inventory sync alone cannot release it.

The model can supply `integration` and `destination` together to `plan_task`. For a new monitor or home routine the exact title resolves only against the current reply. Otherwise use the listed identifier. The server binds a single source, account or definition, the current revision and the time the plan was saved. An automatic task reserves one ordinary schedule when it becomes eligible. The public question comes from the plan. It never expands event text. Keep dates and other public details in the question if the source does not give a fixed date.

Changing the condition, losing its source or reversing a match can block the task or withdraw a result. Review and save a stopped plan to try again. A dormant plan itself spends no inference allowance. Its underlying monitor, opt-in assessments, triggered work and any document updates use their existing allowances. No scheduled job can approve a write.

## Shortlists and requirements

State a price limit with an explicit currency and basis, dates, preferred airlines, lodging and other requirements in chat, and Pip records them. Change saved requirements in the topic details under **Topic Actions → Edit Requirements**. The web filter switch belongs to the owner. Enabling it adds dates, airlines and lodging to public queries, including parallel checks. A conversational change to those filters turns sharing off. Prices and free-form private notes stay out of the automatic filter. A public brief itself is always sent to the researcher.

Within a topic, compare named options yourself or ask for public research. A search may return a structured shortlist with two to four options. The worker checks shape, amount evidence, dates and the presence of the exact HTTPS source in the report. It cannot independently guarantee provider prices or inventory. Unsupported structured output falls back to the written answer. An option whose price fails the check stays in the list without an amount, and its description starts with “Price not confirmed”. No additional inference call is required for the comparison.

Prices can be written as `169,00 €`, `CHF 1'299.–`, `1.299,00 €` or `1 299,00 €`. One point or comma before exactly three final digits has two readings. A comma counts as thousands, as in `CHF 1,299`, except on pages from countries that write decimals with a comma, such as `.de`. A point counts as thousands only there, or for a currency without decimals such as the yen, so `CHF 1.299` is not confirmed. The limit of a web monitor also decides if it is under 100: at a limit of 1.75, `EUR 1.799` can only be the fraction. Percentages, units that are not money and currencies with three decimals keep the fraction. A bare `$` or `¥` belongs to the country of the page. The same reading applies to web monitors, price checks, stated costs and documents. A model number, a refund, a range or a multiple such as a million is never taken as a price from a message or document. In a document, an amount that could also be a rate, a quantity or another country's dollar goes to review.

Use **Select**, **Dismiss** and **Restore** on the shortlist. Only the owner changes a selection. Each decision checks the displayed revision. The latest report and up to eight earlier price points appear in the app. Options absent from the latest report retain their previous state and are marked as missing. A changed requirement marks older research as outdated and invalidates running or deferred results. The project budget tracks expenses separately from the price test on an individual offer.

## Simulate an extension

In Main Chat, name the project and ask “What happens if we extend the Japan trip by four days?” Waddleby calculates the hypothetical end date, full days between plans, inclusive overlaps and current budget headroom. It checks active project windows through seven days after the later end date and open tasks that depend on the project. At most eight other plans are shown. It does not infer extra prices, check a live calendar or apply changes.

Proactive reviews also consider a gap of two full days or less between plans. The reviewer judges whether travel or setup makes it material. For a goal that could justify a more expensive alternative, it can select one existing public price question from a saved scenario. The scheduler rechecks its revision, eligibility and budget. The private goal is never inserted in the search.

## Compare whole plans

Ask Pip to record a first cost, then open the topic details and choose **Topic Actions → View Budget**. Set the group size and add costs. Use **Edit Limit** to set a total or per-person ceiling. A per-night limit applies to a single quote. The ledger counts each line at exactly one stage. Move a cost from estimated to selected, committed or actual as the situation changes. Per-person forecasts scale with group size. A committed or paid line keeps the headcount at that point. Shared expenses count once per unit. The server calculates totals in integer units of 0.0001, rounds the displayed equal share and keeps currencies separate.

Try these messages inside a trip project.

> We’re two people. The current flight estimate is CHF 900 per person. The hotel costs CHF 190 per room per night for three nights. We share one room. Record both expenses.

> Compare leaving a day earlier at CHF 820 per person and paying for a fourth night at the same rate. Keep the current plan in place.

The flight saves CHF 160 across the group. The extra room night costs CHF 190. The forecast changes from CHF 2,370 to CHF 2,400. A switch would cost CHF 30 more. Open **Compare a Plan** to create your own version. Use the existing expense name to replace that cost. Choose **Exclude** to remove an estimate in just that version. A scenario cannot remove or replace an existing obligation or payment.

The conversation tools `record_costs` and `compare_plan` record owner-reported costs and hypothetical changes respectively. A comparison launched in Main Chat needs an explicit topic or one unambiguous new or linked project. Detailed figures stay with the project. The owner can review and edit the numbers on the native clients.

## Investigate one missing rate

Use **Look up a missing price** with one self-contained, public question about one unit. Give the currency, quantity and split. If the missing cost could reverse a saving or exceed a budget, the worker can schedule a single public check for this version. Otherwise the owner can request **Check Price**. A quiet or paused installation waits. No rate is assumed while the comparison is incomplete. The break-even amount is the total for the extra expense, even when several units are needed.

The check counts as scheduled AI work and uses the topic slot. The researcher receives a date, a question and a currency. Keep the question free of personal details. The worker checks the quote, currency and source. An unsupported result stays unresolved. The rate needs a fresh check after 24 hours. Editing and saving the scenario starts a new version. The server withdraws pending checks when inputs change and holds quiet-hours results until the brief.

## Apply and undo a decision

Only an owner action can select a shortlist entry or **Use This Plan**. Waddleby snapshots priced selections in the budget, updates an explicitly linked decision task, flags tasks tied to previous dates, adds the current decision to following topic documents and pauses matching monitors. Frozen documents and source reports stay unchanged. Pip can estimate a shifted stay using the earlier nightly rate if the selected lodging covers the original trip exactly. The estimate needs an availability check.

Pip uses the meaning of the task in the owner's language. On a shortlist, scenario or new research, `taskId` points to an eligible decision task in that project. On `create_topic` with research it must be one unambiguous starter title. A single comparison can inherit that association from its public brief without disclosing any task ID to the researcher. Editing or reopening the task invalidates the link. A selection can settle “Choose a venue” while “Sign the lease” stays open. Older comparisons without a link leave tasks unchanged.

**Undo** restores the most recent decision in that topic if no affected version has moved. The before-image stays on the server. An edit from another client can block undo. It never replays a withdrawn notification or an external action. A budget entry, scenario, selection or decision cannot send a message, pay, make a reservation or approve a provider write.

## Project records

Start with a topic and an estimate for Lake Hotel of CHF 570. Send this text or a PDF containing the same facts.

> Lake Hotel confirmed reservation LH-4392. Check-in 2027-04-03, check-out 2027-04-07. Total CHF 640, deposit paid CHF 120. Free cancellation until 2027-03-25. Balance due 2027-03-28.

Open the link on the answer, or **Topic Details → Documents → Timeline & Changes**. The active timeline orders dated items by their start or end, then uses the record date for undated items. Changes shows earlier versions, dismissals and Undo. Review shows open questions. Main Chat can file a document under a matching project. When the destination is unclear, choose an existing project or create one in **For You → Project updates**. Filing is independent of external approvals.

For the example, CHF 120 is paid and CHF 520 remains committed. Together they replace the CHF 570 estimate, so the forecast increases by CHF 70. Paid and refunded amounts describe cumulative values for one reference. Report incremental installments with the new paid-to-date amount. A cancellation withdraws the unpaid commitment. A paid deposit remains actual spending until there is evidence of a refund. Currency conversion is never implicit.

Each record keeps its source and supporting excerpts. A changed total, mismatched dates or an incomplete source can lead to review. A clearly supported correction can replace an earlier reading. The latest current change for an item can be undone while affected costs and work still match. Undo restores eligible future reminders and stops replacement checks. It never repeats an already issued notification or changes a provider. If a pending comparison is stale, choose **Recalculate** to review the latest impact.

The reader chooses a reminder lead from the owner's instructions and the consequence of missing the cutoff. It can use a specific new deadline label, keep a date with `lead: off`, or request an interval such as `2h` or `168h`. Without a new lead, an existing one carries forward and the default for a new item is one day. For a date without a time, whole-day leads use 09:00 on the earlier local day. The worker handles the local time zone, quiet hours and cutoff. A repeated record cannot rearm a cancelled or delivered reminder for the same cutoff. An owner can still choose to be reminded separately.

A confirmed, refundable price can use a matching, completed public research question to watch for a lower total. Without a suitable question use **Watch for a Lower Price** on the record. Only public information belongs in the question. The existing monitor checks comparable quotes as scheduled AI work until the cancellation cutoff. It never rebooks anything. Check fees, taxes and availability with the provider.

## Linked work

In one turn, `track_commitment` can name an expected result and `plan_task` can cite that unique new title in `after`. An existing prerequisite needs its listed ID. Ambiguous titles, cycles and stale versions fail validation. Cross-topic dependencies release a status signal. A dependent public search never receives a private prerequisite's contents.

## Morning preparation and outcomes

During the existing fifteen-minute preflight, Lark can prepare a short draft or checklist for a single cited, ready, manual task. The worker validates the task and agenda at release. A missing or stale result leaves the ordinary brief available. The starting point is local, expires from the day view on rollover and cannot complete the task, start a public search or approve a send.

Use `track_commitment` to distinguish the outcome, its proof, blocker, next step and who owes it. `revise_commitment` changes the next step and blocker on the same revision-checked item. `resolve_commitment` requires the owner’s confirmation excerpt. Confirmed records and verified connector events have their own evidence paths. Look up previous outcomes with `search_context` in their original conversation.

## Continuous review

**Project Review** under **Activity → Updates** checks blockers, cancelled prerequisites, approaching deadlines, outdated evidence, price overruns and alternatives. Balanced checks locally every six hours. Proactive reviews hourly. Recent changes can bring a review forward. **Check Now** performs a local review. Quiet and Pause All suspend automatic reviews.

An unchanged finding stays dismissed. In Proactive mode, changed project facts can use a scheduled, tool-free review. The reviewer weighs the consequences and can stay silent even for an overdue item. Opportunities already have their own delivery path. The worker checks the current revision before dispatch, at completion and before releasing a held result. Open **For You → Project reviews** to follow a finding back to its project.

### Private preparation

Balanced can use a scheduled review for a goal with an explicit next step. Proactive can consider a goal without an explicit next step. Both require an unblocked manual task. The reviewer gets a bounded snapshot, can prepare a draft or checklist and can choose silence. Nothing is sent, booked, researched publicly or marked complete by that review. The task, topic and evidence revisions gate the result. Dismiss it under Project Review. An unchanged assessment does not start a second search.

For a real approaching deadline, the reviewer can defer the decision to a specific time strictly before it. One recheck per unchanged assessment counts as scheduled AI work. The normal admission rules still apply. Check Now remains local.

### Dependencies between plans

The reviewer can compare the dates of active projects and current confirmed records, a correction that changes the order of two events, and a selected flight and stay a day apart. Only the relevant titles, dates and any comparable nightly quote are included. The reviewer can choose an existing item or stay silent. Go rechecks the dates, reconstructs the message from the current evidence and links the related project. A departure before check-in prompts a question because a flight might arrive the next day.

Balanced can spend a scheduled check on a changed potential conflict. Proactive can also check the existing single-project findings. Checks count as scheduled AI work. Manual refresh stays local. Changes invalidate pending assessments and held notices. Already delivered messages stay in history.

## Opportunities

**Activity → Updates** and the topic details show changes backed by published checks from the last seven days. A cheaper option is compared against the selection, or against its own earlier quote when nothing is selected. Rates in different currencies or with an unknown price basis do not support a savings claim. Lodging comparisons require matching dates. For flights the calculation covers the fare and identifies date changes. Exact shared project references can also reveal an incompatible date range in a related project. The notification uses the original check’s delivery policy. There is no second push.

Pip withdraws an opportunity when the offer disappears, a selection changes the comparison or the supporting evidence no longer applies. Dismissal suppresses a repeat of the same price. Updated evidence may produce another recommendation. This view adds no polling or model calls.

An availability suggestion requires a current, open offer that was previously unavailable from the same listing for the same dates. A missing result is insufficient. The decision uses the existing project constraints and dismissal rules. Owner-requested monitor targets appear before other suggestions. No extra interrupt or public request is generated.

## Correct a project

The conversation agent can call `replan_topic` when the owner changes a confirmed constraint. Each change carries a concise label, a shareable fact and the IDs of the affected tasks, public searches or monitors. A correction raised in Main Chat creates a link there and puts the project note inside its destination. A topic speaker can only revise the current topic. Repeating the same label and fact does not restart work. Archived topics, stale inputs and work outside the supplied scope cannot be modified.

The worker validates the complete change in the reply transaction before publishing it. Pending, running and deferred checks with obsolete assumptions are withdrawn. Completed findings remain readable and get a freshness warning. A planned task retains its dependency edges. A revised standalone public brief can run again, subject to the normal scheduler. Other affected steps wait for review. Only the review state reaches tasks in another topic. A monitor with a revised public brief starts a new comparison history. Without a replacement it stops.

The conversation agent decides whether the owner actually confirmed a change and which work it affects. Check the latest decisions and next step in the topic details. Unrelated saved work stays intact. Ordinary forwarding is still available without replanning.

## Maintain a topic document

New topic documents follow project changes by default. Existing documents and documents in Main Chat remain fixed. Expand **Document Details** and use **Keep updated with this topic** or **Follow revised searches** to choose. **Check for Updates** requests a review of a tracked topic document. Choosing **Changes** reads the neighboring edition and compares the title and text locally. Restoration appends a version. It never removes history.

The worker coalesces decisions, forwarded facts and delivered findings for at least 30 seconds. It can review up to four eligible documents together in one scheduled check. Each check receives complete, size-bounded documents and concise evidence from the same topic, without notebook tools, connector tools or web access. Oversized documents remain available for manual revision. An unchanged check updates freshness without appending an identical edition. A stale or frozen edition cannot accept a delayed edit. Automatic maintenance is silent. It never posts the editing payload to chat.

A revised public search has its own scoped input. A replacement can revise the previous search document only while the exact edition is still followed. Otherwise its findings get a separate card. Source links are extracted from the selected edition. Open the cited page to check whether it supports the claim.

The topic's Research section groups published reports with their last saved date, revision and stale status. Each edition lists added and retired HTTPS citations compared with its predecessor. These are quoted references, not verified website changes. Open a link explicitly to visit it. The private editor requests ordered, unique replacements against an exact revision. Ambiguous or overlapping replacements fail atomically.

## Watch for a public change

Ask in a topic or use **Tasks → Web Monitors → New Web Monitor**. **Review in Chat** prepares an unsent draft in the selected conversation. Try “Watch one-way nonstop flights from Zurich to Tokyo on April 12, 2027 for one adult. Let me know once below CHF 900 including all taxes. Stop April 1.” Avoid names, account details and private documents in public questions.

The `monitor_topic` tool records the public question, comparison, end time, optional linked task and whether to repeat. `manage_monitor` can pause, resume or stop. The app offers these controls and **Check Now**. A monitor stops at its deadline or when a linked task completes or is cancelled. The default horizon is 30 days.

| Condition | When Pip reports |
| --- | --- |
| Below, at most, above or at least | A sourced decimal observation passes the exact threshold in the requested unit. No currency conversion. |
| Available | The researcher reports availability with a source. |
| Changed | The first supported value establishes a baseline. A different observed value can trigger an alert. |

Numeric and availability watches default to one match. Change watches repeat by default. Repeated numeric matches must clear the condition before triggering again. A missing source or incomparable quote is unverified. Public websites can hide inventory, personalize prices or become outdated. Always check the linked source before relying on a result.

Monitoring is scheduled AI work with the existing single turn per topic. The first check is eligible after 15 seconds. Stable values can back off to a week. Changes can bring the next check forward to 12 hours, and observations near a threshold or end time can shorten that to six hours. Missing evidence backs off. The next check is an eligibility time. Quiet initiative and global pause hold new checks. Quiet hours allow work but hold the alert for a brief. A newer contradictory observation can withdraw a held result.

The public observer receives the question, date and expected measurement format. The worker holds the threshold and previous reading. The current definition and latest comparable reading are rechecked for delivery. The newest eight observations per monitor are visible in the app. An alert never authorizes a booking, purchase, calendar change or message.

## Topic details

Select the topic name in an open conversation. On Mac, the details open beside the chat, also with **Shift–Command–O**. On iPhone, they open as a sheet. Task totals come from all non-cancelled tasks. The board combines the current decisions, recent feedback, active checks, monitors, latest documents, files and upcoming deadlines from the same workspace stream. It does not poll or call another model.

## Reproduce a decision

In **Activity → Decision Lab → Proactive checks**, inspect the expected and observed results of 18 synthetic scenarios. They run on a fixed clock without a model, database writes, personal content or live provider calls. Use the live trial comparison separately to estimate missed changes and actual call volume.

## Verification

Use `go test -race ./...` and `sh deploy/chat-test.sh` from the backend. Set `WADDLEBY_APP_DIR` to the Apple source directory to include native WebSocket checks on macOS, and add `apple` to run only those. No personal connector records or provider writes are required.

## Recurring meetings and suggested actions

Migration 125 adds an index of delivered meeting recaps, a short-lived calendar opening list and dismissal categories. Keep the current API, worker, agent and clients together. No extra credentials or provider scopes are needed. The primary calendar scan requests recurringEventId. Only its hashed, grant-scoped identity is used for continuity. The worker compares at most six previous occurrences within 90 days and checks the conversation history boundary before use. A different series or a new access revision starts without earlier context. There is no title-based backfill. Meeting notes shared from Mac stay in their chosen topic. They are never assigned to an online series by a guessed title.

Suggested next steps are computed on the server when For You refreshes. One eligible Main Chat item may appear in the ordinary morning brief. There is no new push category. Pausing automation, Quiet initiative and quiet hours suppress these suggestions. Only Proactive schedules document comparisons. A private Lark job compares up to 1,600 characters of a followed, outdated project document against a later same-topic decision. It has no tools or memory lookup. The worker limits new comparisons to three per rolling day and requires citations to both sources for a positive finding. The document, decision and access checks run again before display. A missing, empty or invalid finding produces no card. No suggestion approves a change.

