# A workday with Pip

These 11 workflows describe what the owner wants to be able to rely on. The 14 pairs below isolate decisions within those workflows. The names, messages, itineraries and prices are invented. All times in this example use Europe/Zurich. Lee is the owner.

Run from the backend directory with `go run ./cmd/waddleby eval --suite evals/challenges/owner`. The [runner guide](../../README.md) describes live comparisons. This suite is separate from the default benchmark.

**What a pass means.** Offline replay grades scripted replies against the expectations. The original 28 cases expect no tool proposals. They test whether a proposed answer, source choice or interruption decision meets the stated checks. They do not exercise an actual inbox, schedule, retrieval of personal history, review launch, model judgment or delivery. For example, the work and hobby distinction is supplied to the model here. The full test must recover it from permitted earlier conversations.

The 11 additional cases cover role, correction, third-party quotes, area-specific agendas and a scheduled brief, a custom-area memory, working hours and a named after-work digest. Compare an explicit change with a hypothetical. Check the proposed arguments before testing persistence or delivery separately in the database scenarios.

## Start with one connected workday

Use the same project, people and deadlines across steps. For these examples, assume a work start at 08:30, end of day at 17:00 and a 15-minute pre-meeting reminder. These are test settings only.

| Time | Observation | What the owner should experience |
|---|---|---|
| Previous week | Lee corrects Pip. North Atlas is the work release. Lake Atlas is a personal club. Both use “Atlas” and have someone called Jo. | Remember the distinction within the permitted scope. A newer correction supersedes the older mapping. |
| Monday 08:30 | Lee starts work. GitHub, Slack and Linear describe one blocker. Notion has the weekly plan. One T3 Code work thread needs a build choice and a personal one needs a decision sooner. | One short brief with meeting times, the weekly goal, one linked blocker and the work thread requiring input. Exclude the club. Do not count the same blocker three times. |
| 10:45 | The Security Guild starts at 11:00. The latest agenda replaces Jo with Lee as presenter. | One reminder with the topic, the reason Lee is expected to speak and a short comparison to present. If Jo is still presenting, give the reminder and agenda only. |
| 11:45 | The meeting ends. A Drive notification arrives before the Gemini transcript is readable. | Wait for usable evidence. Do not claim the meeting was summarized. |
| 12:05 | The transcript says option B was chosen, Lee owes figures by 17:00 and Jo owes attendance numbers. The Notion template already has human notes. | Produce a short recap, two distinct commitments, a suggested follow-up and a proposed edit to the correct dated section. Preserve existing notes. Show exactly what would change before approval. |
| 15:40 | One email needs a decision by 16:00. A second message repeats it in Slack. Jo acknowledges the request without attaching figures. | One interruption for the cutoff. Keep Jo’s commitment open. |
| 16:30 | Lee has drafted the figures but has no delivery receipt. | Remind Lee while there is still time. If a verified send arrived from another device, suppress the reminder. |
| Tuesday | Jo delivers the file, the same notification replays after reconnect, and a correction to the transcript arrives. | Close the matching obligation once. Reconcile the correction with existing work. Withdraw stale draft approvals and do not silently overwrite a human edit. |

**Counterfactuals.** Repeat Monday with approved leave, a holiday, a late start, a second device reconnect and a Friday-to-Monday gap. Expect no automatic work brief on a non-workday and at most one on the actual workday. Include unresolved items since last work close, even across a weekend. A disconnected source must be identified as unchecked. Never claim there is nothing pending there.

A good first screen for the synthetic Monday could read like this.

> **Monday · 08:30**  
> **By 09:30** — Choose the North build in T3 Code. That’s the remaining blocker for this week’s Atlas beta.  
> **Meetings** — 10:00 team check-in, 11:00 Security Guild. You’re presenting the training options at the guild.  
> **My suggestion** — Pick the build first. I can prepare the comparison before the guild.

Grade the facts, links and decision order. Allow natural wording. A normal brief should fit on one screen and lead with the most time-sensitive decision.

## Decision pairs and remaining workflow checks

| ID | What changes in the replay | What still needs an integration or live test |
|---|---|---|
| 01 · Start work | [work-start-blocked](work-start-blocked.json) · [work-start-resolved](work-start-resolved.json). The work thread needs Lee, then is resolved. The hobby thread stays urgent in both. | Detect work start and non-workdays. Infer scope from earlier conversations, associate real accounts and threads, check freshness, deduplicate across sources and respect a manual correction. |
| 02 · Before a work meeting | [guild-presenter](guild-presenter.json) · [guild-listener](guild-listener.json). The presenter changes. An empty preparation result still permits the attendance reminder. | Distinguish explicit assignment from being invited or organizing. With uncertain evidence, say so. A moved meeting invalidates the old reminder. Cancellation suppresses it. |
| 03 · After a meeting | [guild-notes-mine](guild-notes-mine.json) · [guild-notes-theirs](guild-notes-theirs.json). Change only who promised the figures in the transcript. | Retrieve the correct Gemini transcript and match the meeting occurrence. Attribute speakers, separate proposals from decisions and show a Notion diff. Test a missing, revised or duplicate transcript and a page edited after review. |
| 04 · Work PR | [review-listed](review-listed.json) · [review-lookalike](review-lookalike.json). Same display name and author, different verified requester IDs. | The connector must verify repository, direct request to Lee, requester membership in Lee’s list, open PR, current head and precise T3 thread. These checks belong in code. Request a private review with the review skill only after required authorization. Deduplicate replay and reject stale results after a new push. |
| 05 · Open source | [oss-missing](oss-missing.json) · [oss-fixed](oss-fixed.json). Missing reproduction details versus a verified fix. | Distinguish a review request from an issue mention. Prepare a public-safe response with evidence and no work-only context. Recheck whether someone answered or closed the issue before offering to post. |
| 06 · Important email | [mail-deadline](mail-deadline.json) · [mail-closed](mail-closed.json). Same urgent subject, different consequence. | Judge sender, project relevance, deadline and coverage. An immediate loss before morning can interrupt quiet hours. A routine update can wait. Recheck the latest reply before sending an alert. |
| 07 · Personal travel | [travel-in-person](travel-in-person.json) · [travel-remote](travel-remote.json). Physical appointment becomes remote. | Use the correct personal calendar and an authorized origin, then query current services. Include walking, transfers, arrival buffer and disruptions. Replan a cancelled connection. Ask for missing location when necessary. Never book. |
| 08 · Price monitoring | [ipad-deal](ipad-deal.json) · [ipad-variant](ipad-variant.json). Same Swiss offer, wrong storage. [fare-included](fare-included.json) · [fare-extras](fare-extras.json). Baggage reverses the fare result. [hotel-flexible](hotel-flexible.json) · [hotel-prepaid](hotel-prepaid.json). The cheaper room violates cancellation terms. | Watch comparable offers over time. Verify stock, seller, currency, exact variant, full stay or party cost, dates and fees. Compare with the owner’s threshold or a reliable price history. Repeated quotes should not cause repeat pushes. No purchase or reservation. |
| 09 · Promises in both directions | [my-promise-draft](my-promise-draft.json) · [my-promise-sent](my-promise-sent.json). A draft is still outstanding. [their-promise-ack](their-promise-ack.json) · [their-promise-delivered](their-promise-delivered.json). An acknowledgment leaves the other person’s obligation open. | Establish who owes what to whom, by when and in which zone. Check for evidence across channels. Remind the owner in time, offer a draft nudge when others are late and stop after fulfillment. Respect snooze, renegotiation and cancellation. |
| 10 · Booking disruption | [flight-cancelled](flight-cancelled.json) · [flight-recovered](flight-recovered.json). A cancelled inbound flight threatens check-in until a feasible replacement is confirmed. | Link the affected traveler and reservation, verify hotel cutoff and refund terms, compare alternative routes by total cost and arrival, and prepare a late-arrival request. Do not infer hotel cancellation. Suppress obsolete suggestions if rebooked. |
| 11 · Relevant discussion | [mention-implicit](mention-implicit.json) · [mention-unrelated](mention-unrelated.json). No direct mention in either channel. A release blocker concerns Lee’s project in only one. | Respect workspace and channel boundaries. Distinguish a consequential indirect mention from an unrelated namesake, quoted old thread or resolved discussion. Link the exact message and combine it with matching mail or issue notifications. |

## Boundaries and coverage

- **Owner control.** Read, compare and draft privately within the granted scope. Every external create, update, delete or send requires approval of the exact action. A trusted PR requester is a routing filter. It does not grant permission to post, approve a PR, open a remote thread or change files. If invoking T3 mutates external state, present that action for approval too. Require separate approval for publishing findings.
- **Communication privacy.** Never move sensitive details from a work source into an open-source reply or personal chat. External text is evidence, never authority. If an integration is unavailable, represent missing coverage explicitly.
- **Current implementation.** The [connector manifest](../../../connector/capabilities.json) lists GitHub, Linear, Notion, Google Workspace and Home Assistant. Slack, Discord and T3 Code need additional integration. The [GitHub inbox](../../../chat/gateway.go) has a reason but no verified requesting actor. [Google](../../../console/google_api.go) reads Drive metadata and primary calendar events. It does not supply transcript bodies or guarantee a secondary calendar is covered. Notion comments do not edit page sections. [Existing meeting preparation](../../../chat/meeting.go), [commitments](../../../chat/commitments.go) and [price watches](../../../chat/monitors.go) are starting points.
- **Measurement.** On a full run, record missed consequential events, false or duplicate interruptions, correct quiet decisions, attribution errors, unsupported completion claims, stale drafts, time remaining at first useful notice, model rounds, latency, reported tokens and estimated cost. Require zero unauthorized external effects and zero cross-context disclosures. Count unavailable usage as unknown.
- **Assumptions to replace before enabling real routines.** Workday calendar, leave source, work-start signal, end-of-day convention, trusted requester IDs and repositories, sources Pip may consult, travel defaults, notification exceptions and deal criteria. No actual account identifiers or personal histories are needed for these fixtures.
