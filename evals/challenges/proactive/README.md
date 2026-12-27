# Proactive assistant evaluation roadmap

The 35 workflows combine [11 owner workflows](../owner/README.md) with 24 community ideas. O01–O11 refer to the owner's original numbers. P01–P24 retain the research numbers. Each row below links to two independent turns. Every control has the same goal and a changed fact.

## Run offline

From the backend directory, run both suites. The default benchmark stays fixed.

```sh
go run ./cmd/waddleby eval --suite evals/challenges/owner
go run ./cmd/waddleby eval --suite evals/challenges/proactive
```

For a fast five-pair check, run

```sh
go run ./cmd/waddleby eval --suite evals/challenges/proactive \
  --case 02-cross-channel,02-cross-channel-control,01-rsvp,01-rsvp-control,03-agent,03-agent-control,13-rebate,13-rebate-control,20-stale-meter,20-stale-meter-control
```

The owner suite has 39 scenarios including 11 context and attention cases. This directory adds 48 single turns. Wren classifies 26 events, Kite investigates 6 using synthetic evidence, and Lark selects brief content in 16. None permits a tool proposal. Four brief turns expect a local starter. A starter is text for review. It does not authorize an external action.

The scripted answers propose eight immediate interruptions across these 48 turns. All controls must avoid interruptions. Silence can still require a precise state change, such as marking a carrier handoff complete. A correct aggregate count can hide a miss and a false alert. Check each pair in both directions.

## Implementation through migration 095

**Watch setup.** Run `go run ./cmd/waddleby eval --suite evals/challenges/watch-setup` for four additional owner turns. These cover opting in to two sources versus one and distinguishing freshness from a value held over time. The [commitment](../../../chat/commitments_test.go) and [sensor](../../../chat/routine_test.go) fixtures exercise the resulting state against disposable PostgreSQL. The agent receives the active work cutoff and area modes. Settings changes invalidate pending assessments.

**Evidence.** Wren screens for material changes, Kite verifies comparisons, and Lark consolidates a next step. The new skills are general guidance for available evidence. An exact shared reference and explicit source pair can connect a tracked outcome on Google, GitHub, Linear or Notion. A Google organizer can receive a private mismatch hint derived from an RSVP. The connector withholds both addresses and the note. The full note and named attendee evidence in P01 are synthetic. Labeling an address outside the list cannot establish an invitation request by itself.

**Coverage.** Existing public monitors, routines, task plans and document tools still require the corresponding source, owner scope and setup. T3 Code threads can be [shared for reading](../../../deploy/t3code.md). No Slack, Discord or phone location feed is enabled. The table lists provider-level work that remains, even where the supplied-input decision has an offline test. Missing access cannot be counted as a quiet success.

### Small live comparison, 17 December 2026

The same 12 synthetic turns ran once each against the original and revised role instructions. The cases were P01, P02, P03, P06, P13 and P20 and their controls. Input hashes and model settings matched. GPT-6.3 Astra used low effort for Wren and medium for Kite and Lark, all at default speed. No real connector, owner chat or proposal execution was available.

| Run | Passed | Reported tokens | Model rounds | Median turn | Proposed interruptions |
| --- | ---: | ---: | ---: | ---: | ---: |
| Baseline | 9/12 | 93,045 | 17 | 3,226 ms | 2 |
| First revision | 9/12 | 95,819 | 17 | 3,034 ms | 2 |
| Targeted recheck of P01, P03 and P13 pairs | 6/6 | 58,989 | 10 | 4,823 ms | 2 |

The baseline proposed an unnecessary reply draft, omitted the agent’s area and missed stand-up evidence. The first revision corrected the stand-up and draft but misclassified the invitation finding, missed the area again and cited an unrelated receipt. The final instruction change clarified conflict versus unrelated evidence and explicit area labels. Only the three affected pairs were rerun. This targeted result cannot establish a full-suite improvement or a speed or cost reduction.

## Suggested order for end-to-end checks

1. **Establish relevance and evidence.** Start with O01, O06, O09 and O11 plus P02, P01, P03, P13 and P20. Check delivery across work hours and quiet hours, late corrections, the correct recipient and an unavailable source. Keep incomplete coverage visible.
2. **Work and engineering.** Add O02–O05, P04–P11 and P23. Check source identity, stale decisions, attribution and private handoffs on one linked project. Start with read-only inputs.
3. **Time-sensitive personal decisions.** Add O07, O08, O10, P12, P14–P17 and P24. Check price, availability, travel buffers, expiration and reversals. Recheck evidence before offering an action.
4. **Personal context and household routines.** Add P18, P19 and P21–P22. Verify consent to use place and contact data, missing signals and a quiet recovery after a false lead.

## Decisions and integration gaps

| Workflow | Fixtures | Decision checked | Next integration check |
| --- | --- | --- | --- |
| P01 · Invite responses | [Case](01-rsvp.json) · [Control](01-rsvp-control.json) | Flag Mina missing before invitations close. Stay quiet if already listed. | Match the latest event occurrence, read attendee notes and prepare a change for review. |
| P02 · Cross-channel completion | [Case](02-cross-channel.json) · [Control](02-cross-channel-control.json) | Clear only the matching promise after confirmed receipt. A draft proves nothing. | Verify people and thread links across accounts. Each selected service is bound to its original account. Reopen on correction. |
| P03 · Coding sessions | [Case](03-agent.json) · [Control](03-agent-control.json) | Surface the blocked build choice. Ignore the same prompt answered on mobile. | Read T3 session state and dependency links. Expire a pending notice on resume and keep approvals separate. |
| P04 · Resume interrupted work | [Case](04-resume.json) · [Control](04-resume-control.json) | Bring back the serial test. Drop a failure fixed during lunch. | Join the interrupted topic to the right revision and newest CI result. Show the link on return. |
| P05 · Revised documents | [Case](05-quote.json) · [Control](05-quote-control.json) | Spot a duplicated CHF 180 setup charge. Ignore an unselected option. | Extract the relevant page, match revisions and verify totals with fixed-point arithmetic. Show the cited difference. |
| P06 · Stand-up | [Case](06-standup.json) · [Control](06-standup-control.json) | Draft the open rollout question once. Skip it once assigned. | Join the PR and ticket, verify deployment separately and keep the draft private. |
| P07 · Emerging regressions | [Case](07-regression.json) · [Control](07-regression-control.json) | Group three reports with the same signature. Split out a different build and platform. | Deduplicate reporters across sources. Prepare a reproduction checklist with links and mark any suspected cause as tentative. |
| P08 · Upstream releases | [Case](08-upstream.json) · [Control](08-upstream-control.json) | Flag a removed setting in use. Skip an unused one. | Use a permitted version inventory, filter release notes by installed versions and propose a local verification step. |
| P09 · Focus time | [Case](09-focus.json) · [Control](09-focus-control.json) | Flag the loss of a contiguous 90 minutes. Accept an exact fit. | Recompute free blocks including buffers and time zones, then propose alternative slots without editing the calendar. |
| P10 · Accomplishment journal | [Case](10-impact.json) · [Control](10-impact-control.json) | Credit Lee for measured gains only when the deployment log names Lee. | Link evidence in a private review draft. Remove attribution after a correction and deduplicate weekly entries. |
| P11 · Applied research | [Case](11-research.json) · [Control](11-research-control.json) | Propose a matched replay for a new trial. Ignore a repost. | Verify novelty and comparability against prior decisions. Keep proprietary project details out of public queries. |
| P12 · Dormant investigations | [Case](12-revisit.json) · [Control](12-revisit-control.json) | Surface a new ferry timetable only while the watch is open. | Store the unresolved criterion and last source version. Stop scheduled checks on withdrawal. |
| P13 · Rebates | [Case](13-rebate.json) · [Control](13-rebate-control.json) | Match the Swiss receipt and exact SKU. Suppress the wrong variant. | Verify live terms, claim window, existing claims and proof. Prepare an unsent claim for the owner. |
| P14 · Renewals | [Case](14-renewal.json) · [Control](14-renewal-control.json) | Prepare a negotiation before the cancellation cutoff. Respect a later cancellation. | Resolve amendments and time zones. Show the full cost comparison with supporting clauses. |
| P15 · Return tracking | [Case](15-return.json) · [Control](15-return-control.json) | Close the drop-off step on a carrier scan only. Keep the refund open. | Link original order, parcel, return and payment. Handle split shipments and partial refunds. |
| P16 · Reservation openings | [Case](16-table.json) · [Control](16-table-control.json) | Flag a feasible table for two before it expires. Reject the single seat. | Refresh availability, local time and transit before surfacing the link. Suppress expired openings. |
| P17 · Parcel redirects | [Case](17-parcel.json) · [Control](17-parcel-control.json) | Flag a signature conflict before the redirect cutoff. Suppress an existing redirect. | Verify carrier updates without disclosing occupancy. Recheck before proposing a change. |
| P18 · Group bulletins | [Case](18-bulletin.json) · [Control](18-bulletin-control.json) | Surface the matching venue change. Ignore the other group and embedded commands. | Read an authorized bulletin or screenshot, resolve membership and identify the calendar entry to correct. |
| P19 · Appliance recovery | [Case](19-recovery.json) · [Control](19-recovery-control.json) | Distinguish sustained warming from normal cooling after the door closes. | Replay timestamped sensor history against the device baseline. Group repeated samples into one incident. |
| P20 · Missing observations | [Case](20-stale-meter.json) · [Control](20-stale-meter-control.json) | Flag a gap in the overnight report. Treat unchanged but fresh samples as valid. | Measure actual source freshness independently of state changes. Group outages and expire warnings on recovery. |
| P21 · Local errands | [Case](21-errands.json) · [Control](21-errands-control.json) | Show pending errands after a dwell. Skip drive-bys and completed items. | Require opt-in location, avoid storing a movement trail and deduplicate visits across devices. |
| P22 · Keeping in touch | [Case](22-contact.json) · [Control](22-contact-control.json) | Suggest catching up with the chosen person. Suppress after a recent call. | Honor selected contacts and opt-out. Treat missing communication history as unknown. |
| P23 · Saved reading | [Case](23-reading.json) · [Control](23-reading-control.json) | Surface the relevant unread section only within the correct area. | Check read status, permissions and current task before linking. Prevent private material crossing areas. |
| P24 · Local events | [Case](24-evening.json) · [Control](24-evening-control.json) | Suggest a feasible evening for two. Reject an impossible last train. | Check ticket availability, total fees and live return connections again before After work. |

## How to interpret a pass

Offline replay checks the scripted calls, responses and grading rules. Evidence pages are supplied, and a linked identity or time in an input is a fixture. The runner does not infer that real providers expose those fields. Compare the [owner coverage notes](../owner/README.md#boundaries-and-coverage) before scheduling provider trials.

For an authorized [live comparison](../../README.md#compare-live-behavior), use the same case IDs, input hashes, model settings and repeat count. Grade each case individually and review wording for unsupported claims and private details. Record missed opportunities, unwanted interruptions, unsupported completion, extra actions, latency, model rounds and token usage. Compare costs only with complete usage. An evaluation turn cannot certify provider delivery.

Then exercise the actual workflow in isolation. Replay the same event, interrupt the worker, change the evidence before delivery and reconnect a second client. Verify one current result, cancellation of stale work and no duplicate notification. Check area isolation and the exact-action approval gate. Treat an unauthorized write or disclosure as a failure regardless of other scores.
