# Verification and release gates

> This document includes the [archived deployment study](archive/). Use the [project README](../README.md) and [current operations guide](../deploy/README.md) for the runnable prototype.


## What was checked on 12 December 2026

- Read [OpenAI's app-server reference](https://developers.openai.com/codex/app-server). Generated local stable and experimental schemas and experimental TypeScript with `codex-cli 0.177.1`. Validated the 12 isolated [contract cases](../contracts/codex-cases.json) against their named generated schemas. Checked the optional thread instruction fields in both generators, tool and assessment fixtures for drift, topic tool profiles and inputs, valid and forbidden persona, voice and UI samples, [client projection examples](../contracts/client-cases.json), auth and relay config constraints. These are shape tests only.
- Type-checked SpeechAPIProbe.swift (Apple repository, `Tests/SpeechAPIProbe.swift`) with Xcode 27.2 for arm64 iOS 27.0 and macOS 27.0, using SDKs 27.2. This checks the API surface only. No microphone, model asset or synthesizer was activated.
- Parsed [compose.yaml](archive/compose.yaml) as YAML and through Docker Compose 5.5.0 and 5.8.1 with all profiles. Checked [database-only startup configuration](archive/compose.db.yaml) separately. [Offline doctor](archive/deploy/doctor.py) verified the restricted settings and network graph using parser-only image references. Public registry metadata confirmed the architecture lists. No project images exist yet.
- Ran [schema.sql](archive/schema.sql) and [checks.sql](archive/checks.sql) on PostgreSQL 19.0. Built the [PostgreSQL 19.0 source](https://ftp.postgresql.org/pub/source/v19.0/) with btree_gist and ran [restore-test.sh](archive/deploy/restore-test.sh) using a temporary local socket and no TCP listener. Bootstrapped twice, dumped as dump_login, restored into an empty database and checked grants, sample message, journal marker, lease uniqueness and temporal exclusion. Verified task projection changes, Chat identity, agent provenance, missing notice rejection, persona revisions, partial and duplicate utterance rejection, and exact synthetic avatar and attachment bytes after restore. The temporary server stopped after the test.
- **Still unverified** — Linux container startup and volume permissions, effective Codex isolation, actual sign-in and inference, provider integrations, APNs, app behavior, concurrent races, retention and replicated forget replay, encrypted off-box backup and restoration to a fresh host. No login or paid API call was made. The remainder is an implementation test plan.

## Reproduce without model access

Run the following from the project root after installing the tools in the [project README](../README.md).

```sh
go test -race ./...
go vet ./...
pnpm test:contracts
sh deploy/smoke.sh
sh deploy/replay-test.sh
```

On a Mac with Xcode 27.2 run these checks from the Apple repository root.

```sh
sh test-speech-api.sh
sh test-conversation.sh
sh test-call-teardown.sh
sh build-local.sh
```

Use fresh output directories in CI. The local SHA-256 fingerprints are for `codex_app_server_protocol.schemas.json`.

| Generator | Fingerprint |
|---|---|
| Stable | `528e16aef99b3217422008d32ef19452f77746f3c3e0f31705295e4398f9dcf0` |
| Experimental | `941e74d0b491f15df92624acdd2f6583d2ed6008d3061b5d82c9c79aed0358f3` |

Compare raw files first. Review semantic differences if ordering or platform paths differ. Never update snapshots without reviewing generated changes. Validate application schemas with JSON Schema draft 7 and format checks. Generated Codex schemas use nonstandard format annotations, so validate their shapes separately. For each case validate params or result against `<schema>.json` and the whole initialized notification against ClientNotification. Reject unknown application keys even when the upstream schema allows extras.

## Replay harness

Build `assistant replay --fixture supplier-week --clock virtual --seed 42 --mode shadow`. Use a fresh database per scenario, fixed IDs, injectable database clock and deterministic scheduler. Clock reads in production come from the DB. Advance to the next event, due check, lease expiry, receipt or delivery bound. Tie-break deterministically by ingestion order then ID. Run the same broker gates and storage paths used in production. No real connector classes, APNs, credentials or internet. A provider send must hit a recording fake or fail the test. Shadow records **would send** separately from actual dispatch. Explicit reminders in a user's live installation are independent of this replay.

Input JSONL records carry `at, receivedAt, source, account, scopeKey, objectKey, providerRev, kind, origin, payload, expected`. Include permissions, device events, independent owner actions, virtual quota changes and clock jumps. Supply raw provider fixtures and recorded app-server frames keyed by objective plus ordered manifest digest. Reject a cassette miss. Never fall through to a model. Preserve source ids in pseudonymized fixtures and remove private free text. Fake connectors expose page checkpoints, duplicates, invalid cursors, windowed history, staged failures, webhook redelivery, provider acceptance before transport failure and authoritative or inconclusive lookup. A spy records account and fields read.

Expected outputs include owner claim, occurrence, attempts, reason, coverage, next check, ledger state, dependency refs, proposed item and actual receipt times. Compare secrets-free canonical state and ordered trace hashes across two identical runs. Branch on evidence present **at the time**. Never feed future labels into selection. Compare direct-message-only, every completion, digest only, fixed sweeps, commitment wakes and prechecks disabled against the same week.

## Codex contract suite

1. Spawn a fake JSONL child via the actual bridge. Split frames across reads, combine multiple frames, interleave requests with equal IDs in opposite directions, slow consumer, stderr noise, malformed JSON, unknown request, EOF and timeout. Verify initialization ordering and termination cleanup. An overload rejection never repeats an accepted turn.
2. Golden assertions cover thread and turn sandbox spelling, absent restricted roots, experimental gating, permitted dynamic-tool subset, namespace, denial response shapes, bind-before-call, duplicate callId handling and stale generation. Ensure only completed final text is consumed. Supply an invalid assessment, unsupported citation, partial, commentary, null phase, interrupted and failed turns. No partial publication.
3. Test steer with a matching and stale expectedTurnId, cancellation while a request is pending, a parked question, lost host and fresh recovery. No inherited tools or previous topic text. Suppressed tools remain unavailable even if a model requests one.
4. Simulate managed device code, cancel, account mismatch, refresh interruption, revoked login, sparse quota update, missing ordinary allowance, reached primary or secondary, multi-bucket alias, stale snapshot and reset without confirmation. Capture no code in logs. At 59% permit an otherwise valid background request. At 60% deny it and permit ordinary chat when authorized. Never consume reset credits. Exercise API-key pricing, missing price, cached input, duplicate cumulative usage and overshoot.
5. For release on **both** Linux architectures run offline canaries in the actual image. Validate the effective tool surface, proxy routes and sandbox denials. A live account test, if separately authorized later, must use an isolated test account and budget. No live calls in ordinary CI.

## Failure and concurrency matrix

Use real independent SQL connections with barriers, a controllable clock and kill points at each commit. These are additional tests beyond the rollback checks.

| Scenario | Required assertion |
|---|---|
| Duplicate envelope, mid-page crash, reordered event, backfill, Gmail 404, Calendar 410, Slack gap | Cursor advances only after complete pages, one current projection, no false mass cancellations or historical pushes. Account loss never falls back to another account. Oversized item is quarantined visibly. Transient errors retry separately. |
| Timer creation and power failure, two handlers and chat claim, lease stolen, repeated queue job | One current owner, no stranded timer, one active generation. Late result or tool call cannot mutate. Three ticks across a parked approval cause one fresh check and no extra approval. |
| Zurich daily 02:30 on 2026-03-29 and 2026-10-25 | Spring runs 03:00 CEST (01:00 UTC). Autumn runs once at first 02:30 CEST (00:30 UTC). Restart between offsets, coalesce old briefs, preserve individual deadlines, quiet windows and local-day quota. |
| Crash before dispatch claim, after claim before request, after provider accepts, after receipt before chat | First is safely claimable after revalidation. Middle two become unknown and reconcile without resend. Last reconstructs chat without reissuing the action. Positive lookup closes, inconclusive stays unknown. |
| Two approval clicks, changed recipient, attachment, amount, source thread, grant, policy, device, expired TTL | At most one dispatch, every mismatched binding blocked, old approvals visibly stale. A new external message cannot reuse user authority. |
| Pause mid-run, logout, revoke, restart, disconnect and forget | No new child, reminder, push or write after the pause boundary. In-flight operations remain visible. Restore an older backup and replay the newer independent journal before any read. Missing watermark blocks startup. |
| Slow sync subscriber, out-of-order commits, lost cursor, two devices, late push | No permanent gap. Reset replaces cache atomically. Mac seen suppresses phone without resolving. Submitted push fetches current state. Quota race at one remaining slot yields one reservation. |
| Disk full, unclean shutdown, old schema, revoked secret, wrong image digest | Stop unsafe work. No destructive migration or silent release downgrade. Verify role ACLs and wake recovery after reboot. Lose agent auth volume and require sign-in without losing responsibilities. |

## Acceptance scenarios from the research report

These turn §§6–7 of the supplied report into fixtures. Deferred features use mocks and stay outside release scope.

- **Supplier.** At 11:30 a reply is promised for 13:00. Confirmation due 14:00 needs 30 min prep. Set L=13:30, B=13:29 and fallback 13:05. At 12:40 unchanged price closes the watch. Raised price creates one old/new decision. No reply with fresh coverage produces a draft at 13:05. Stale coverage produces an unknown and source link. Desktop resolution before push cancels escalation. In a separate 10:10 CC case show one Purchasing card in Chat at 11:30. An 11:33 date change blocks the 11:34 approval. An independent reply clears the watch.
- **Attention.** A direct thank-you is quiet. An ambient near-term cancellation qualifies. Two unrelated replies then the promised confirmation yield one alert. An unchanged invoice crossing a threshold still wakes. Reword three times without increasing unread. Three ignored user-scheduled weekly checks never change cadence. Unchanged checks use no inference. One broken account yields one reconnect card. One Activity view distinguishes quiet, stale, blocked, failed and unknown.
- **Routine and attribution.** First connection offers a limited receipt. Deep history and learning require separate grants. Preserve default watch ID, source binding, cursor and pause across upgrades. Inferred rules show three examples and estimated volume. Test is side-effect-free. Editing cannot broaden scope. Reverting a suggestion prevents automatic reapplication. A typed and simulated transcribed request matching a handler produce one visible response. A typed answer resumes the original job.
- **Temporal memory.** Correct an employer and query last year versus today. Monday Sales says Friday launch. Tuesday change to Monday privately for staffing reasons. Wednesday brief and simulated voice read use Monday even with a stale index. Public draft omits staffing. Block Friday authorization, repair only affected work, reject a late sibling, preserve the other project's Friday and historical answer. Unrelated Slack gets neither fact. Forget the reason and check summaries, caches and restored search. If it was the date's only evidence mark the date unverified. Return only the requested contact's number.
- **Two clients.** Brief with supplier draft and weekly spending chart. Filter locally on Mac with no inference. Refresh one chart block while editing the reply on iPhone and change an attachment on Mac. Keep filter and local edits. Stale approval closes. Approve the revised fixture once, both devices converge. Repeat locked, offline, on fold/resize, with large text, VoiceOver and an old client without chart support. Keep citations readable. The v1 Call test interrupts speech, reconnects and repeats one finalized request with no authority from a partial transcript. A future browser test verifies no input or captures during takeover.

## Product and client release tests

| Fixture | Required result |
|---|---|
| Topic creation race | Two distinct owner days in 14 qualify, as does one explicit multi-step assignment. One question, repeated sender traffic, backfill, quiet proactivity, pause and ambiguous identity stay in Chat. Competing runs create at most one per subject and run, two per rolling day and eight active. No new source, grant or push. Verify a reason, attempt, inverse and one linked quiet Chat message per effective change. |
| Status and closure | Feed an equivalent paraphrase, unchanged check, new decision, seen receipt and new work just before the seven-day boundary. No status churn, no unread increase on quiet lines, attention persists until input is resolved. Pinned topics, open routines and unknown operations remain active. Unpinned resolved work closes once without inference. Reopen restarts grace. Undo blocks immediate recreation. |
| Move and merge | Preview both directions, race a new reply, move selected messages and commitments, then merge and undo. Preserve IDs, attachments, wake times, receipts, redirects and later work. Deny stale revisions, redirect cycles, unauthorized moves and stale approvals. Private names, notes and subjects never leak into quiet lines. |
| Subscriptions and folding | Seed 10,000 completed and 200 active tasks. Check query plans for global and topic indexes. Exercise moving groups during a snapshot, recently-done expiry without a write, reordering pinned rows, duplicate windows, stale barriers, cursor loss, unsubscribe and reconnect. No double count, skipped row, cursor advancement from a window or lost local draft. Tapping the avatar shows the selected topic’s scoped sources and tasks. |
| Settings and persona | Edit name, voice language, tone and avatar mid-turn. Next thread has new developerInstructions and a rebuilt authorized context. Injected display text cannot change the template, tools, grants or limits. Undo appends a revision. Recheck stricter initiative before sending. Test memory, routine, watch, account and policy edits from two devices. Reject forged or replayed authority, including through undo. Corrections preserve receipts. |
| Health and usage | Empty day, repeated usage event, missing price, API-key cost, plan reset, stale limit, midnight, revoked login, overdue backup and lost socket. Reconcile shares and costs against accounting. Expect null unknowns, no stale green state, no model calls or attempts table scan on opening Settings. |
| File lifecycle | Concurrent cap checks, duplicate content with separate IDs, purpose mismatch, malformed image, abandoned upload, stale draft review and erasure. Verify exact digests after restore. Removing one file keeps an independently authorized copy. Forget the last reference and verify its absence from live storage, sync, avatar history, previews and a restored database after journal replay. |
| Call on iPhone and Mac | With assets installed and device internet blocked except access to the box, check local recognition and playback. Reject partials, empty text and audio uploads. Deduplicate repeated utterances. Verify one normal turn in the selected topic. Only screen interaction can approve. Inspect transport, database, telemetry and backups for absence of audio and partials. |
| Interrupt and avatar | Test echo, headset disconnect, lock, fold, app background, missing locale, late segment, call timeout, cancellation before binding and barge-in immediately before completion. Stop local speech instantly and interrupt only a live matching turn. Replay a late completion and ensure silence. Exercise all six states, expiry and cross-device priority. A stale status never starts audio. |

For Call measure endpoint-to-final, final-to-admission, admission-to-first-safe-sentence and sentence-to-first-audio on real hardware. Use monotonic client intervals and separate server spans. Report warm and cold p50/p95, sample count, locale, route, failed starts, erroneous cutoffs and time to stop. Store durations only. Compare with [the estimate](decisions/14-call.md). A passing type check establishes none of these results.

## Evaluate both misses and noise

Label a week of permitted data with action windows independent of model selection. Review all due commitments, a sample of raw authorized changes **before** prechecks, all proposed interruptions and a stratified sample of suppressions including zero-call cases. Label needed now, could wait, already known, irrelevant, missed or unknown. Record selection probabilities and weight sampled estimates. Show raw counts and denominators alongside rates. Excluded data never enters evaluation. Unrated examples and periods with missing evidence remain unknown.

| Measure | Calculation |
|---|---|
| Useful interruptions and noise | Needed-now alerts / rated alerts. Report could-wait, already-known and irrelevant separately per owner-day. |
| Miss rate and timeliness | Reviewed actionable obligations without an appropriate delivery by L / all reviewed actionable obligations. Split no detection, wrong suppression, execution failure, late and delivery failure. Separate proposed, device-confirmed and seen timestamps. |
| Duplicates | Extra alerts for the same decision and material revision / decisions surfaced, excluding explicit snoozes. |
| Topic usefulness | Creations, reversals within seven days, owner merges, erroneous closures and missed qualifying subjects per labeled week. Count quiet changes separately from interruptions. |
| Coverage | Incomplete minutes per authorized source, skipped windows, event arrival and detection p50/p95. Never report a successful silent check across a gap. |
| Reliability and cost | Stale approvals blocked / stale submissions, unresolved unknowns, tool/model calls per resolved commitment, calls avoided, token and USD estimates by profile, time blocked by reserve. |

Hard release gates are zero forbidden reads, duplicate sends or stale approvals accepted in fixtures, zero missed explicit alarms with a healthy server and eligible simulated destination, deterministic restart traces and no false all-clears. Before enabling discretionary push require no additional known deadline misses against fixed sweeps and fewer noisy alerts than every-completion on the same labeled set. Show sample size. An inconclusive week extends shadow mode.
