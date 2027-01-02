# Waddleby development stack

Start with [Caddy and HTTPS](web.md#first-install), then configure [Slack](slack.md), [Google OAuth](web.md#google-oauth) or the [unofficial Discord connector](web.md#discord). Use a single HTTPS hostname for web settings, pairing and callbacks.

## Upgrading an existing Compose installation

Leave the website generator’s `compose.waddleby.yaml` unchanged. For a manual installation, back up `.env` and preserve the project name, volumes, credentials and local override files.

- Connector, push and voice overlays are gone. Remove them from `COMPOSE_FILE`. See [Settings that moved to the web app](#settings-that-moved-to-the-web-app) first.
- Change each remaining `compose.NAME.yaml` path to `deploy/compose/NAME.yaml` for `caddy`, `plan`, `metrics` or development `replay`. Keep `compose.yaml` first and Caddy last. Leave your own `compose.override.yaml` in place.
- Run `docker compose config --quiet` and check `docker compose config --services` before restarting. Never remove the volumes as part of this change.

## Settings that moved to the web app

Apps at Google and Slack, Apple keys, models, calls, push, the quick check of updates and the switches for background work are now in the web app under **Settings → Server**. A change applies at once, without a restart. Every connector is available without choosing it first.

**What happens to your old settings.** The first start with this version takes them over, once. After that the page decides, and the log names the variables you can delete. Your accounts stay signed in.

1. Update the files of the installation and run `python3 deploy/prepare.py`. It renews `private/apps.json`, which passes the old settings on, and the permissions of the message bus.
2. Run `docker compose up -d --wait --force-recreate nats`, then `docker compose up -d --wait --remove-orphans` (add `--build` for source). The `triage` service is gone, because its work moved into the gateway. Its orphaned container can no longer sign in to the bus.
3. Open **Settings → Server** and compare. Then remove `private/apps.json`, `deploy/compose/triage.yaml`, `deploy/compose/model.yaml` and `deploy/compose/metrics-triage.yaml` from `COMPOSE_FILE`, delete the variables below from `.env`, and delete `google_oauth.json`, `google_pubsub.json`, `apple_maps_key` and `apns_key` from `private/`.

| Variables | Now under Settings → Server |
| --- | --- |
| `WADDLEBY_SLACK_*`, `private/google_oauth.json`, `WADDLEBY_MEET_EVENTS_*`, `private/google_pubsub.json` | **Apps**, with as many Google and Slack apps as you need |
| `WADDLEBY_APPLE_*`, `private/apple_maps_key` | **Apple Weather and Maps** |
| `WADDLEBY_MODELS_*` | **Models for each kind of work** |
| `WADDLEBY_DECISIONS_*`, `WADDLEBY_TRIAGE_*` | **Quick check of updates** and **What the quick check may do** |
| `WADDLEBY_LIVE_VOICE_API_KEY` | **Calls**, now also with an address and a model |
| `WADDLEBY_APNS_*`, `private/apns_key` | **Notifications on iPhone and iPad** |
| `WADDLEBY_SCHEDULED_AI`, `WADDLEBY_CONNECTOR_CHECKS`, `WADDLEBY_UPDATE_TIMING` | **Background work** |

The keys now lie in the private volumes `web_mcp`, `web_access` and `plan_home`, without encryption of their own, like the keys of your accounts already did. They never go back to the browser. Include these volumes in your backup. Migration 184 adds one table for the switches. To return to an earlier version, restore the backup from before the update.

**With a file from the website generator.** Keep your `compose.waddleby.yaml` for the first start, so that its settings are taken over. Then create a new one with the generator, which also adds the storage for the other apps. Enter a key for the quick check again, because it was in the service that is gone.

With Helm the same values are taken over and the notes after the upgrade name them. The chart now lets the gateway and the API reach public HTTPS by default. Set `network.gatewayHTTPS` or `network.apiHTTPS` to `false` if you don't want that.

## Research is always done by a team

The choice of a single researcher is gone. If you had chosen it, larger questions now go to a [team](chat.md#a-research-team) that also checks its sources. The same goes for topics where you had dismissed two reports. Pip had sent one researcher there since. **Expect higher usage for them:** on the live web a team used about ten times as much of the plan as one researcher. Nothing has to be changed. Apps from before this release still show the choice, and it has no effect. Going back to an earlier version restores your old choice.

## Upgrading self-hosted screening

Existing screening settings keep working. A [screening model on your own server](connectors.md#another-provider-or-your-own-server) can now have an API key and up to 20 seconds per batch. The one exception is a server with a public address and plain `http://`. Triage no longer sends events there, and they go to the agent until you use HTTPS or a private address.

## Database upgrades

Migration 168 closes what was still open in the old queue for external writes and keeps what happened to it. An open booking draft becomes a question. It also removes the parts of the database that belonged to that queue, so an older API or worker cannot run against it. Upgrade every service, the web app and the Apple apps together. Approvals in linked accounts are not affected.

Migrations 166 and 167 remove personal apps and turn each card under a reply into a [widget](../docs/decisions/19-widgets.md). A saved app stays as a document that shows its source.

Migration 155 cancels approval cards for local changes created before migration 005 and removes a filter from every history read. Automatic answer messages from before migration 007 show up in history again. No released version created either.

Migration 159 records the scorer’s confidence and what an update may do in the middle of a conversation. It changes no existing row. Upgrade the worker, agent and triage service together. If the triage service is older or newer than the worker, events go to the agent unscreened. An older worker rejects assessments from a newer agent that use the new field.

Migration 156 removes the private flag that kept some topics and tasks from before v0.1.0-beta.1 away from the model. It deletes nothing. Private topics leave the app and stay in the database. Private tasks are cancelled. To see whether you have any, run `SELECT name FROM assistant.topics WHERE in_workspace AND NOT codex_visible` before upgrading.

Migration 161 adds three tables for the optional [T3 Code connector](t3code.md). It changes no existing data.

Migration 165 lets one message carry several images. It links each existing file to its message and keeps every ID. Upgrade the worker and agent together, because an older agent ignores the images after the first.

The LAN overlay `deploy/compose/lan.yaml` is gone. Use the [Caddy overlay](web.md#https-with-caddy), which also answers private addresses only. Replace `lan.yaml` with `caddy.yaml` in `COMPOSE_FILE`, set `WADDLEBY_HOST` to the old `WADDLEBY_LAN_HOST` and `WADDLEBY_CADDY_TLS="tls internal"`, and trust the new root certificate on each device. The address moves from port 8443 to 443. Passkeys keep working for the same hostname. Update the callback in your Google and Slack app, and pair Apple devices again with the new address. `deploy/prepare.py` stops while `.env` still names the old overlay.

`WADDLEBY_FAST_MODEL` and `WADDLEBY_DEEP_MODEL` are gone. Set a model for each kind of work under **Settings → Server**. `deploy/prepare.py` stops and names the replacements if `.env` still sets one. See [the settings](agents.md#configuration).

Migration 130 adds local day context and a flag for routine work held for later. Back up the database and private content together before upgrading. Apply the migration before restarting the API, worker and agent with matching versions. See [daily briefs](agents.md#briefs) for worker behavior and model use.

Migration 107 adds display labels for linked accounts. Apply it before starting the new worker. [Web setup](web.md) describes the optional settings and account overlays.

Migration 106 permits the chat role to postpone a brief item while its conversation is busy. Apply it before starting this worker. See [ChatGPT plan setup](plan.md) for the optional provider and API services.

### Removed settings

Some settings only had one sensible value or repeated another one. An old value that matches the new behavior logs a warning. Any other value stops the start, and the message says what to do.

| Setting | Now |
| --- | --- |
| `WADDLEBY_WEB` | The web app has its own container. |
| `WADDLEBY_LIVE_VOICE` | Calls are on while a key is saved under **Settings → Server**. |
| `WADDLEBY_ADAPTIVE_ROUTING` | Always on. With the optional screening model, single events and batches with a protected one go straight to the agent. Compose installations without the plan overlay had this off. |
| `WADDLEBY_APNS_TEAM` | Renamed to `WADDLEBY_APPLE_TEAM`, which weather and maps already use. The old name still works in this release. |
| `WADDLEBY_GOOGLE_REDIRECT_URI`, `WADDLEBY_SLACK_REDIRECT_URI` | The callbacks are `/oauth/google/callback` and `/oauth/slack/callback` below `WADDLEBY_WEB_ORIGIN`. The Caddy overlay sets that address from `WADDLEBY_HOST`, the chart from `web.origin`. Without one it is `http://127.0.0.1:8080`. In this release an old value still counts as the address if no other is set. If both are set and differ, the gateway does not start. |
| `connectors.googleRedirectURI`, `connectors.slackRedirectURI` in the chart | `connectors.google: true` and `connectors.slack: true`. The chart still accepts the old values if they match `web.origin`. |
| `WADDLEBY_PLAN_BACKGROUND`, `planBackground` in the chart | Background work always runs on your ChatGPT plan, as by default with Compose. The chart and the [host directory overlay](plan.md) had it off, so the first start or upgrade there asks you to set `true`. `WADDLEBY_SCHEDULED_AI=false` and `WADDLEBY_CONNECTOR_CHECKS=false` turn off those parts. Memory upkeep has no switch of its own. Pausing in the app stops everything. |
| `WADDLEBY_INVESTIGATION_MODE` | Always `sources`, as by default. Follow-up checks search synced records and never your messages. |
| `WADDLEBY_BOOKING_MODE` | Always `shadow`, as by default. The comparison only fills a report in Activity. |
| `WADDLEBY_TRIAGE_WINDOW`, `usage.triageWindow` in the chart | Direct messages wait about 20 seconds and everything else up to 15 minutes. See [how long an update waits](findings.md#how-long-an-update-waits). Any old value only logs a warning. |
| `WADDLEBY_BUSY_UPDATES` | Always `adaptive`, so an update that matters can [interrupt a reply](findings.md#updates-during-a-conversation) or add a quiet note. The default was `observe`, where every update waited. |
| `WADDLEBY_WAKE_PATTERNS` | Always `adaptive`, as by default. |
| `WADDLEBY_QUIET_HOURS` | 22:00 to 07:00 until you choose your own in the app under **Settings → Your Day**. Hours saved there already won over the variable. |
| `WADDLEBY_MCP_SERVERS` | Add the servers in the [web settings](web.md#tools-keys-and-backup) and allow their tools there. Permissions of the old entries do not carry over. The `mcp_<name>` secrets are no longer read. |
| `WADDLEBY_MODELS_<ROLE>_SPEED` | Calls and quick web questions always use the priority tier. Only `ultrafast` in a call ever had another effect. |
| `WADDLEBY_MODELS_LOOK_UP_*` | Quick web questions always use GPT-6.1 Terra with low effort. |
| `WADDLEBY_GOOGLE_OAUTH_FILE`, `WADDLEBY_GOOGLE_PUBSUB_FILE` | Always `private/google_oauth.json` and `private/google_pubsub.json`. |

Sorting updates from connected apps (`WREN`) now uses GPT-6.2 Sol wherever no model is set. Compose already did this. Helm installations used GPT-6.3 Astra. Choose GPT-6.3 Astra for it under **Settings → Server** to keep it, or if your plan has no Sol.

The agent refuses a reasoning level that OpenAI doesn’t offer for a known model, such as `none` for GPT-6.2 Sol. The message names the levels you can use. See [the settings](agents.md#configuration).

Run `python3 deploy/prepare.py` after updating. It checks `.env` and refreshes the files it made.

### Changed models

Five kinds of work have a new recommended model or reasoning level, chosen by comparing models on made-up cases in December 2026. No setting is new or gone, and nothing changes where you have set the value yourself.

| Work | Before | Now | To keep the old one |
| --- | --- | --- | --- |
| Requests in a call | GPT-6.3 Astra, high | GPT-6.2 Sol, medium | Not possible. As before, calls have no setting. |
| Sorting updates (`WREN`) | GPT-6.2 Sol, low | GPT-6.2 Sol, medium | `WADDLEBY_MODELS_WREN_EFFORT=low` |
| Contradictory evidence (`KITE_COMPLEX`) | GPT-6.3 Astra, high | GPT-6.3 Astra, low | `WADDLEBY_MODELS_KITE_COMPLEX_EFFORT=high` |
| Topics and follow-ups (`ROBIN`) | GPT-6.3 Astra, medium | GPT-6.2 Sol, low | `WADDLEBY_MODELS_ROBIN_MODEL=gpt-6.3-astra` and `WADDLEBY_MODELS_ROBIN_EFFORT=medium` |
| Browser (`JAY`) | GPT-6.3 Astra, medium | GPT-6.2 Sol, medium | `WADDLEBY_MODELS_JAY_MODEL=gpt-6.3-astra` |

- **You set a model or effort for `KITE` or `KITE_COMPLEX`:** contradictory evidence stays exactly as it was, including `off`. `KITE_COMPLEX` still covers it together with combined research, which has not changed.
- **You set only a model for sorting updates (`WREN`):** its reasoning rises from low to medium with that model too. Set the effort to keep it.
- **You set only an effort for topics (`ROBIN`) or the browser (`JAY`):** it now applies to Sol. Set the model as well to stay on Astra.
- **You set only a model for topics (`ROBIN`):** its reasoning falls from medium to low with that model too. Set the effort to keep it.
- **Long project reviews** stay on GPT-6.3 Astra with high effort unless you set a model for topics.
- **Your plan has no Sol:** calls use GPT-6.3 Astra with high effort and topics use it with medium effort, as before. Set the models of `WREN` and `JAY`, or sorting updates and the browser fail. `waddleby plan check` names what is missing.
- With Helm, use `models.wren.effort`, `models.kite-complex.effort`, `models.robin.model` and `models.jay.model`.

## Upgrading to 105

Migration 101 moves owner content into the private content volume. Migration 102 allows simultaneous independent public searches. Migration 103 stores new memory counts per reply. Migration 104 links newly saved notes to their assistant reply. Historical counts alone cannot identify which notes were saved, so existing receipts have no retroactive links. Migration 105 adds the global assistant role and isolates the optional welcome message. Existing notes retain their categories. Pull a new profile checkout after upgrading. Stop writers and verify a backup before upgrading. Rebuild the Compose configuration and all services together. See [file layout, backup and recovery](content.md).

## Optional live voice

The default stack supports on-device dictation without an OpenAI API key. For two-way calls, add a key under **Settings → Server → Calls**. **Test** checks it without a call. The project needs access to [GPT-Live 1.2](https://developers.openai.com/api/docs/guides/live/) and an available API balance. A Codex login alone does not start a voice session.

Another provider works if it offers the same live sessions as OpenAI below its own address. Removing the key turns calls off. The Apple app checks authenticated `GET /v1/chat/voice` for enablement. This does not verify billing or model access. After consent, one authenticated POST exchanges a WebRTC offer with audio, data and optionally one outgoing camera track for an SDP answer. Only chat receives the key. Keep SDP and HTTP bodies out of proxy logs. The device needs WebRTC connectivity to OpenAI. A new session is billable, so the app does not recreate it automatically after failure.

Live voice uses client delegation, so the reasoning runs on this server's own agent and the owner's plan. The project key pays only for the live voice. For a client with managed calls, chat also opens a WebSocket to the running session. It reads the transcript, passes requests to the worker and returns results. The provider also copies the audio to that WebSocket and offers no way to turn this off. Chat drops it unread and never stores or logs it. Allow about 130 KB/s of incoming traffic during a call. If the connection fails at the start, the client sends requests over the existing chat transport, as older clients do. After a restart chat joins running calls again. PostgreSQL remains authoritative for submitted work, with the same requirement for explicit owner approval of external mutations. Migration 115 stores completed call metadata and recaps in PostgreSQL. The content volume holds immutable transcript JSON under `calls/`. Back up both. No raw audio or video is saved by Waddleby. Migration 160 links a spoken request to its call, so clients can keep the exchange with the call instead of in the chat. Migration 140 adds up to 6 pictures a minute from video calls, stored with the image previews. The configured background model describes each one, so pictures go to its provider as well as to the live model. `WADDLEBY_CALL_PICTURES_GB` on the worker limits their storage (default 4). The oldest are deleted first. A backup keeps what was deleted later. The configured background model receives bounded transcript excerpts to generate a recap. Normal interactive turns in the same chat can use the last three recaps and retrieve relevant passages through scoped context search. Check [API pricing](https://developers.openai.com/api/docs/pricing/) and [subscription credits](https://developers.openai.com/api/docs/guides/chatgpt-api-credits).


From the project root, run these commands with Docker Compose and Python 3.

```sh
python3 deploy/prepare.py
docker compose -f compose.yaml up -d --wait postgres
docker compose -f compose.yaml run --rm --build -T migrate
```

Preparation creates random credentials and a private NATS configuration in the owner-only `private/` directory. Keep that directory private and back it up separately. Compose mounts individual files read-only for the non-root service users. Running preparation again preserves existing files. Replacing a file alone does not rotate an existing database password.

Postgres listens only inside the internal Compose network. Use `postgres:5432`, database `assistant`, and the login and secret for the specific service. The default search path is `assistant,public`. Published migrations are frozen in `migrations/`. Their SHA-256 hashes are checked against the manifest and recorded in the database. See the [Main Chat guide](chat.md) for the service configuration. Add each new migration as a separate consecutive SQL file and append its SHA-256 digest and filename to `migrations/SHA256SUMS`. Rebuild all roles together. The embedded runner takes the deployment lock, verifies the full history, and applies pending scripts in order.

The upgrade to 014 removes the redundant SQL outbox and its triggers. The pending messages stay in `chat_entries`. Existing legacy logins and nonempty queue schemas remain intact. New installations provision only chat, runtime, broker and dump logins. The old `WADDLEBY_INPUT` stream is no longer used. Existing volumes are left in place.

Migration 015 records the first memory change after each pending Main Chat input. Earlier overwritten cutoffs cannot be reconstructed. The upgrade treats pending messages at or before the last memory reset as separate turns. Let pending turns finish before upgrading to preserve grouped corrections.

Migration 016 adds timing and optional usage metadata to chat turns. Activity can show existing schedule runs, decisions and forwarded notes. Timing and token reporting start with new runs.

Migration 017 adds the [connector inbox, one-time write approvals and optional push delivery](connectors.md). Provider adapters and APNs signing credentials are separate from the default deployment.

Migration 018 adds selected connector states and binds approved changes to the observed resource revision. The [Home Assistant connector](homeassistant.md) is optional.

Migration 020 adds independent wake decisions, delivery checks, task handoffs and bounded follow-ups. Rebuild connector services along with the core roles. Upgrade the API, worker and agent together before enabling Home Assistant controls.

## Upgrading to Waddleby

Keep the existing Compose project name and volumes. Regenerate the Compose files together with the new binaries. Use the `WADDLEBY_` prefix in the host environment and `.env` before running Compose. Keep existing secrets and add `--connector homeassistant` to the preparation step if enabled. Recreate NATS to load the updated subject permissions and restart all roles together. Rebuild the native client separately. The native bundle identifier is `app.waddleby`. Update the APNs topic and provisioning profile if you use push.

Migrations 021 through 024 add Home Assistant watches, notification preferences, a daily brief checkpoint and saved documents. Include them in backups with the rest of the database. Follow the [connector setup](web.md#connectors) to add optional work accounts.

Migration 025 adds delivery rules, topic plans, connector batch details and revision references for related Linear issues. Existing topics start with empty plan fields. Older observations have no priority flag. Upgrade the Home Assistant and work connectors with the backend for full event metadata.

Migrations 026 through 029 add feedback and brief tracking, grouped research reservations, document history and sender-specific feedback. Existing saved documents become version one.

Migrations 030 and 031 add Home Assistant results, one-use retry tracking and cross-connector evidence references. Rebuild the connector containers alongside the worker.

Migration 032 records critical events, screening outcomes and monthly token usage. Existing queued events stay eligible. Refresh the bus permissions and rebuild the connectors. The optional [Decisions service](connectors.md#optional-decisions-service) needs a separate API key. Local grouping works without one.

Migrations 033–037 keep the existing chat and schedule history. The new [connector and decision records](findings.md) distinguish completed reads from heartbeats, bind consent to evidence, track booking revisions, and record work separately from notices.

Migration 038 adds a second, read-only assessment for selected connector events. It stores the routing stage, investigation results with versioned references, and optional draft text held for the brief. Existing reviews retain their approval requirements. The configured model can request matching excerpts from other connected sources. See [what Pip can investigate](findings.md#what-pip-can-investigate).

Migration 039 converts the legacy Main Chat notebook into individually versioned records. It preserves owner IDs, visibility cutoffs and the latest notebook version. It also creates an empty notebook for each existing workspace topic. Migration 040 adds private jobs, signal and read receipts, reflection sources and meeting delivery records. Include these tables in backups. Read [agent roles and verification](agents.md) and [memory and erasure](../docs/memory.md) before connecting the clients.

Migrations 041 through 045 add tracked commitments, private chat files, connector status, delivery feedback and an intake-time index. Files are stored with the chat database. Allow for their size in the backup. A conversation’s published attachment includes the original and a limited model representation. Unpublished parts expire after 24 hours. Locally stored drafts and model prices stay on the device.

Migrations 046 through 050 add local telemetry summaries, counterfactual comparisons and missed updates, account-bound relationships, condition timers and task dependencies. They retain the existing topics, task states and watch definitions. The next automatic step requires a plan. No migration turns ordinary to-do items into background jobs. See [event review, routines and task plans](planning.md).

Migrations 051–053 add project decisions and invalidation, document tracking and public observations. Existing documents stay fixed until the owner opts in. The migration does not start searches, create new accounts or change connector access. See [topic updates](planning.md#correct-a-project).

Migrations 054–057 add event prerequisites, private shortlists with quote history, project requirements and dismissed recommendations. Existing plans keep their manual and scheduled behaviour. Nothing is armed, shared with web research or sent to another app by upgrading.

Migrations 058 through 062 add project budgets, scenarios, single-price research, reversible decisions and continuous reviews. No additional provider, configuration switch or container is required. Existing projects start with one person and no expense entries. Previously recorded preferences stay intact. New selections can add forecast lines. Balanced runs local reviews. Proactive can use existing scheduled capacity for new material issues.

Migration 063 adds source-linked project records, review state and local undo information. Migration 064 links reminders and public price checks to their evidence. Existing attachments and messages are left alone. The upgrade does not import old records or start retrospective jobs. No account, connector or additional service is needed.

Migration 065 lets an open task refer to the decision that can resolve it and allows specific deadline labels for unfamiliar documents. Existing tasks start unlinked. No old task is closed or reminder rearmed by the migration. The agent mounts `./skills` read-only. The bundled procedures work with an empty directory. See [skills](agents.md#skills) and [synthetic evaluations](../evals/README.md).

Migrations 066–069 add retry status on the sync clock, source references for history lookups, feedback on delivered research and the policy used for each new alert. The history views use existing visible records. No new model, account, service or credential is required. Old notices may lack policy details.

Migration 070 adds project lookup receipts. Migration 071 adds dated dependency checks to project reviews. Migration 072 links confirmed deliveries to commitments and makes a follow-up subject to a new approval. Migration 073 stores local-day priorities and the fingerprint of the plan consulted by a turn.

## Upgrading to 091

From 088, pause writers, take a protected backup and verify a restore. Keep the existing volumes, settings and pairing. Run migrations, then restart the enabled services on one build. Migration 089 adds same-conversation quotes, 090 adds inert message panels and 091 records project decision context. Older clients retain the message body and typed feedback. Upgrade clients to use the new controls. A database reset is unnecessary for this upgrade.

## Upgrading to 088

From 087, keep your volumes and settings. Pause writers, verify a recoverable backup, apply migrations and restart the enabled roles together. Migration 088 stores the option IDs chosen on a feedback card. Existing questions and answers remain readable. Upgrade the Apple apps to use selectable options. Older clients can type an answer using the numbered list. No additional connector permissions are needed.

## Upgrading to 087

From 086, keep the current Compose files and volumes. Pause writers, verify a protected backup, migrate and restart all enabled roles with the new build. Migration 087 adds attention snoozes and their current-item views. The worker checks for expiry on the existing reminder clock. Pending questions, approvals and existing commitment notices can be queued for a fresh notification, subject to the usual eligibility and device rules. Task, skill and record review snoozes return in-app. No inference is required.

## Upgrading to 086

From 085, keep the same Compose project, configuration, credentials and volumes. Stop writers, take a protected dump and verify a restore. Apply 086 with the migration service before restarting the updated API, worker, agent and enabled connectors. The migration adds owner feedback on shortlist choices, independent feedback revisions and scoped evidence. It leaves existing choices and budgets intact. Use the matching client to edit feedback. Verify feedback synchronization and the option restore flow before resuming normal use.

## Upgrading to 081

From 080, back up with writers stopped and retain the existing Compose project and volumes. Apply 081 before updating the worker, API, agent and Home Assistant together. It adds the position of a private review within a group. Single-worker jobs retain their old lifecycle. Update Apple clients for the new research presentation. Upgrade existing installs in place unless intentionally resetting a test workspace.

### Earlier upgrades

From 078 retain the project name, volumes, connector selection and credentials. Stop writers and take a verified backup. Migration 079 adds a private draft to each project review. Migration 080 extends memory categories. Apply both before starting the updated chat, worker, agent and enabled connectors. Install matching native clients. No new service, NATS permission or model setting is required. To roll back use the previous images and restore the pre-upgrade database separately.

From 076, keep the Compose project, volumes and credentials. Stop writers, back up and verify a restore. Apply 077 (dismissed suggestions) and 078 (skill feedback by revision) together. Upgrade chat, worker, agent and enabled connectors before reopening the Apple clients. The inference protocol and NATS grants are unchanged. Keep old workers stopped once jobs can hold scheduled returns. A rollback requires the pre-upgrade database and matching binaries.

From 073, back up with writes stopped. Keep the same Compose project and volumes. Apply 074–076 together and update the agent, worker, API, enabled connectors and Apple client. The NATS permissions are unchanged. Verify the restored ledger against the original manifest before migrating. Rolling back requires a fresh database restored from the pre-upgrade backup.

074 adds personal procedures and revisioned use receipts. 075 adds one prepared starting point per task. 076 adds outcome criteria and blockers, then extends evidence lookup. Existing tasks, approvals and message IDs are preserved. No new login, credential or model setting is needed.

When upgrading from 069, retain the Compose project name, volumes, settings, enabled services and credentials. Back up while writes are stopped. Apply the migration and update the worker, API, agent and enabled connectors together. The receipt format now supports mail thread identity. Existing sends do not create retroactive commitments. Update the Apple apps for today’s plan, linked reviews and follow-up drafts. The NATS permissions from 069 still apply.

Regenerate the Compose bundle and upgrade the API, worker, agent and enabled connectors together. Update the Apple apps to see topic overviews, current documents, public monitors and task plans. Keep an existing single-repository GitHub configuration until you have a classic token for the notifications inbox. Use the new generator to choose repository and Notion page filters. Check each action switch when upgrading. An action can be requested only if enabled and still requires individual approval.

The following applies when upgrading from any earlier version, including 050.

**Before upgrading**, check provider histories for any outstanding deliveries. Let connectors report their receipts and stop the enabled sidecars before stopping the worker. Migration 035 expires all pending and approved but unclaimed external actions from earlier versions. They lack an approval fingerprint. Request a new preview and approve again if the action is still wanted. Previously completed and uncertain sends retain their receipts. Update the Apple clients with the server. Older clients cannot submit the required fingerprint.

Use a maintenance window. Update all backend roles together. Stop writes and take a dump using the command below before applying migrations. Keep the previous release and its private configuration with the backup.

Let active turns finish. Stop the services, refresh permissions and run the migration. Recreating NATS applies the new `waddleby.v1.infer.*` permissions.

```sh
docker compose stop chat gateway worker agent
python3 deploy/prepare.py
docker compose run --rm --build -T migrate
docker compose up -d --wait --force-recreate nats
docker compose up -d --build --wait
```

Keep the same project name and preserve all existing account volumes. Set up Slack, Google and Discord [in the web app](web.md#connectors). Keep Caddy last in the source file list. For generated deployments regenerate the complete bundle and use its setup script.

The base file includes chat, gateway, worker, the agent and NATS. Codex is no longer part of the agent. Connect your [ChatGPT plan](plan.md) after upgrading. The old `codex_home` volume holds only the former sign-in and can be removed. Check readiness before resuming traffic.

Rollback requires the previous release, its configuration and the pre-upgrade backup restored into a fresh database. Never attach an older release to a newer schema.

For reproducible release images, set `WADDLEBY_VERSION`, `WADDLEBY_COMMIT` and `WADDLEBY_BUILD_DATE` to a release identifier, commit and fixed commit date before building. Local builds default to `dev`.

## Verify recovery

```sh
./deploy/smoke.sh
```

The script creates two uniquely named Compose projects and removes their containers, networks and volumes on exit. It uses the local password files and fresh database volumes. It restarts the first database, repeats bootstrap, dumps a synthetic dataset using the restricted dump login and restores into an empty database on the second cluster. It also upgrades a copy of schema 013 with queued messages across memory changes, checks the active logins and exercises checksum drift detection. Successful execution ends with a PASS line before cleanup.

Follow the [paired backup procedure](content.md#paired-backup) for current deployments. A database dump alone is incomplete.
