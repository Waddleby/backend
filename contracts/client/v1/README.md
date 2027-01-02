# Waddleby client API · v1

**Contract 1.19.0 · Owner API**

An owner should be able to send a message from a train, lose the connection, and open the same conversation on a second device without creating a second turn. They should be able to snooze a question on Android and bring it back on a Mac without changing the question or authorizing an action. Check both flows against the current development build.

The owner API carries the same operations over two transports. Make HTTP sufficient for every core action. Add the WebSocket for low-latency commands, synchronization hints and previews. Ship a versioned contract bundle with each server release. A client can be built and tested without Swift, Go, PostgreSQL or NATS.

**Versions.** The contract stays at v1. A client accepts any server with at least the minor version it needs, and the server names the oldest client it works with as `oldestClient` in the reply of `GET /v1/settings/login`. A new minor version may add operations, optional fields and enum values a client can ignore. A removal raises `oldestClient` too, and only after two releases of the server and the web app have worked without the field. Outside this window a client says which side to update. Send a new request field only if the server lists its feature, because the server refuses fields it does not know. A changed default that an older client would show wrongly stays off until the client asks for it. See [decision 22](../../../docs/decisions/22-web-container.md#versions).

This release corresponds to migration 112. Use the authenticated handshake to discover features. Never gate a client feature on an operator’s database version.

Project Context lists the keys from workspace.attention.areas. Saving a new valid key with topic_context creates an area with no timing restriction. Other devices receive the name through the usual workspace update. Clearing a topic association does not remove the shared area.

## Conversation profile

Assistant messages can include positive counts in `memoriesSaved` and `memoriesSuggested`. Each records new notes committed with that reply. A suggestion requires review. Missing fields count as zero. These are historical receipts and confer no read access. Later confirmation, edits and erasure do not change them. Keep the message visible when folding forwarding acknowledgments and reactions.

To open a receipt, read `chat.history` with `before: 1` and the reply’s topic as `scope` (omit scope in Main Chat). Match the optional owner-only `Note.savedBy` to the assistant message ID in the returned global and scoped notebooks. Never infer the association from order, timestamps or note text. The field is read-only. Confirmation preserves the link if the text is unchanged. Editing the text, expiration or erasure removes the match. Show a partial or unavailable state if the counts exceed the matches. Never retain old receipt text independently.

The v1 workspace feature `profileContext` uses memory.change with category identity, communication, about, core or conventions. Use identity only for the global assistant role, without an area. Display IDENTITY.md, SOUL.md, USER.md, MEMORY.md and AGENTS.md respectively. A profile entry uses the usual note ID, area and book version. The owner can confirm a suggestion with edit. A trace attempt can include profiles, a list of display paths and revisions used by that attempt. Never interpret a path as a file to open. Read identity and notebook changes on reconnect.

## Web access

An unclaimed server prints a temporary password on startup, valid for 30 minutes. Send it as `bootstrap` with a distinct new password (at least 8 characters, at most 512 UTF-8 bytes) to settings login. The returned session can also authorize v1 chat HTTP requests with the normal contract header. Browser sockets offer the `waddleby.v1` subprotocol on the same origin and send that session as their first text frame within five seconds. No history or previews are sent before authentication. Native clients retain their bearer headers. Locking ends both forms of browser access.

A browser session ends 30 minutes after its last use. Requests that change something count as use, and so does `GET /v1/settings/devices`, which a page sends after a click or key press. Other reads and the saved call record do not. With the `callSession` feature, the caller's words in a `managed` call keep the session open too. A caption without letters or digits, such as `[noise]`, is not a word. The server counts only words that its own connection to the call receives, never a report from the page. Without them the session ends 30 minutes after the last use or the last words, whichever is later.

Once only a call keeps a session open, it can follow the socket, save the record of this call and read the newest messages of the conversation the call started in (`chat.history` with its `scope`, without `before` and `workspaceTag`). That reply is shorter. It has the messages without login codes, the capabilities, the prompts of this conversation without recipient (`line`) and `account`, and a workspace with only the identity, this topic and its schedules. `memory` is empty. Everything else answers 401 with `sign_in_again` and `WWW-Authenticate: Bearer error="insufficient_user_authentication"`, on the socket `sign_in_again` alone. The browser socket closes with 3003. Nothing ran. Keep the page and the call open, and sign in with the current session in `Authorization`. That renews the same session. Do not repeat the refused request by yourself, because someone else may have started it. Any other 401 ends the session.

On an explicitly configured HTTPS origin the login response indicates passkey availability. Begin with passkey register or login. Use the returned publicKey options with the browser credential API, then submit the JSON result with X-Waddleby-Challenge set to the returned id. Registration and removal require a settings session. Each ceremony is single use, verifies the owner locally and expires after two minutes. List registered passkeys with `GET /v1/settings/passkeys` and remove one by its `id` with passkey revoke. `remove` still clears all of them. These routes are additive, so a server without them answers 404.

## Keeping a browser signed in over an update

Before the web app reloads into another version, it sends its unsent text to `POST /v1/settings/handover` and gets a one-time code. The tab stores only that code. The new version removes it first and then calls `POST /v1/settings/handover/claim`. The reply has a new session and the text, and the old session ends. A code works once and for 20 seconds. Locking or a new password ends it. A server before 1.16 answers 404, so the owner signs in again.

## Side questions

The workspace feature `sideQuestions` lets the owner ask beside a conversation without adding to its history. Create a UUID for the panel when it opens and one per question. `POST /v1/chat/side/{panel}` asks, with `topicId` for a topic or without it for Main Chat. Repeating an ID with the same text returns the same exchange. A panel stays with its conversation, holds at most 20 questions and answers one at a time, so asking during an answer returns `work_busy`. Read the panel until the last question is `done` or `failed`. `chat.preview` frames carry the question ID in `replyTo` meanwhile.

A side question sees the conversation, its memory and connected reads set to Always allow. It cannot save, schedule, send or request an approval. `DELETE` forgets the panel and stops an answer in progress. A panel left open is forgotten after one hour without a new question. `keep` adds one answered exchange to the conversation. After that it is ordinary history.

`chat.send` refuses a message that starts with `/btw`. Open the panel instead, or tell the owner that the app does not support it yet. It also refuses `/private`, a command that no longer exists.

## Tasks

`workspace.work` is the one list of what the assistant does for the owner, in the order to show it. A server without it sends no field. An empty list is an empty array. Never build the list from the other records, because two of them can describe the same item.

- `group` is `needs`, `progress`, `todo` or `closed`. Show `phase` as a symbol with a spoken name, and an unknown one as text. `line` is one sentence. `nextAt` is the next check, or the deadline in `todo`.
- `actions` holds complete commands. Send one through `work.change` with `chatId`, `mode` and a new `commandId`. An absent action is not available. Ask before a stop only when `final` is true, because Reopen can undo every other one. A `work_changed` answer means the item moved on. Refresh and offer the new actions.
- `promptId` names the one [prompt](#prompts) that belongs to the item. Show that one and no other. If it is no longer pending, offer no buttons.
- `messageId` is the message that shows the item as a card. Show one card for each item and update it in place. A card never approves anything by itself.

`work.get` returns the page of one item with `log`, newest first, at most 50 lines. An `unconfirmed` result needs its warning. An item that left the list answers `work_changed`. A message about an item is an ordinary `chat.send` to its `topicId`. Quote `messageId` only if that message is in the same conversation.

An item of the kind `reply` is an answer that takes longer than 45 seconds. It left the conversation, which is free for the next message, and its owner message has `movedAt`. The item has the ID of that message, which also shows it as a card. Its `title` is what the owner wrote, and the current step comes with `chat.preview` for that ID. Don't show that step below the assistant's name, and don't treat the message as the running turn of the conversation. The item leaves the list when the answer arrives. A pending prompt with this ID as `groupId` belongs to the card. The feature `longReplies` announces this.

Count the items in `needs` for the badge, without snoozed ones, and add each group of pending approvals once.

## Assistant identity

The guided setup conversation sends `set_identity` at revision zero with the name in `title`, `status` set to `custom`, a color in `avatar` (six-digit `#RRGGBB` or named swatch) and a [SetupPlan](requests.schema.json). The plan can include morning, meeting and followup workflows, working days and times, workOnly and holdPersonal notification rules, and a reviewed personality instruction. Use the server timezone and pass the attention revision from the snapshot. Reject a stale revision and save the identity, rules and brief plans atomically. Replay the same command ID only for identical input. Keep `setup.priority`, `setup.guidance` and `setup.replyExample` separate. The first two share a 1024-byte limit. The example is limited to 1024 bytes. Private agents receive the corresponding questions, validate evidence against each answer, and store only distilled preferences and supported settings. The example can inform writing style but never a personal fact. A later owner color edit wins.

A note may include `concise`, a short rendering of that revision. Keep `body` as the source until the owner accepts or edits the rendering with a versioned memory change. Dreamer’s candidate notes use the existing suggestion and evidence fields. Review uses the same confirmation command. With the `declineSuggestion` feature, send `decline` for a note with origin `suggestion` or `inferred` that the owner does not want. It removes the guess, keeps the conversation and is not offered again from the same messages. Offer `forget_source` separately. It also hides the conversation from the agent, as `forget` does for a saved note. The server treats `forget` for such a note as `decline`, so older clients never hide a conversation by declining a guess.

A global note with `profilePage` belongs to Account or the assistant editor. Show ordinary memories, scoped notes and unresolved suggestions in their original book. A reply receipt still identifies the exact revision saved.

The preferred `setup.ownerName` becomes a global owner note in USER.md. At confirmation, web settings computes `setup.firstDay` from all current accounts with eligible background reads. With none, the review is skipped. Setup text is private system input and never a visible owner message. The scheduled check offers suggestions using ordinary questions. Calendar `GatewayEdit.notes` selects the Drive account for post-meeting checks, or omit it on save to stop. Both services must allow the required automatic reads.

The web session checks `GET /v1/settings/plan` and starts sign-in with `POST /v1/settings/plan` on loopback. Only the agent holds the verifier and registration. Complete sign-in through the same browser and host, then refresh status. Device tokens cannot manage this connection. While connected, the reply can list the `models` that the model settings use, with the work each one does in `for` and whether the plan has each one. A missing model that is `optional` is replaced by another one. Turns that need any other missing model fail. No list means that it could not be read, not that a model is missing.

For later edits use the latest positive revision, the full name in `title` and the color in `status`. Omit `answer`. Photos stay on device. A stale revision requires a refresh. Neither operation changes permission to perform background work.

## Personal context and delivery windows

Negotiate `personalContext`, `attentionRules` and `areaMemory` independently. Use `topic_context` with the topic revision to save or clear a classification. Suggested associations require confirmation. Keep responsibility optional. Area keys can be custom lowercase names, so preserve unfamiliar values. An area is separate from a memory category and never grants new connector access.

Use `workspace.attention.rev` for `set_attention`. `workspace.attention.signIn` says when Pip asks about a new sign-in: `now`, `morning` (after quiet hours) or `off`. `workspace.attention.loginCodes` says what happens to login codes in mail: `hide`, `notify` (sent to the owner) or `show` (readable for the model). Change it with action `login_codes`, the attention revision and the choice in `status`. Offer the setting only if the field is present. The settings snapshot can include `linked`: the area of each account and today’s kind of day, each with an `origin`. Match `linked.accounts[].id` to a gateway account and offer no choice for one that is missing. Modes `account`, `auto_account` and `today` change them. A new valid name in `area` creates an area without a timing rule. For GitHub, `linked.accounts[].repositories` lists repositories and owners (`owner/*`) with an area of their own. Send the complete list in `repositories` to change it, or omit the field to keep it. A repository goes before its owner, and both go before the account. Change it with mode `sign_in_now`, `sign_in_morning` or `sign_in_off`. `quietStart` and `quietEnd` are the quiet hours in force. Mode `quiet` changes them. They may cross midnight, and equal ends turn them off. The same hours apply to push on each device in its own zone, unless its owner turned them off there. The action `initiative` with `Quiet`, `Balanced` or `Proactive` in `title` sets how much Pip does by itself. Replace either the clock (weekday keys and same-day local HH:MM bounds) or one complete area rule, retaining its optional digest title when changing only its mode. Refresh on a revision conflict. Server time includes the start and excludes the end. Work mode holds noncritical notices outside the window. Personal mode holds routine notices inside it. Anytime adds no area restriction. The server groups eligible deferred items and publishes newly visible questions through sync. Clients should never schedule a second local notification.

When `hoursSet` is false, the window is provisional. With `adaptive` enabled, infer routine timing from evidence. Show it as learned or provisional and never describe it as owner-confirmed. Show active timing rules in Notifications. Setting an area to `anytime` removes its timing restriction. The server keeps the area while a project, note, brief, correction, account or repository uses it and otherwise drops it from `areas`. Work and personal always stay.

`workspace.notificationAreas` lists account-scoped notification corrections. To undo one, submit `clear_notification_area` with its opaque id as target and the current attention revision. A correction changes future delivery timing only. Never use it to grant access to an area’s memory.

An optional `area` narrows a named brief to confirmed matches. The `updates` section includes eligible connector summaries. Preserve area on memory edits and distinguish area notes in Main Chat from topic-local notes.

## Account addresses

A connection can include `address`, the account behind it. It appears after the second successful check of a Gmail, Calendar or Drive account. Show it when two accounts share a name.

## Commitment and watch details

On servers with migration 095, a commitment may include an optional `alsoWatch` service key alongside `source` and the shared `cue`. Show both on the same commitment. The server keeps the account bindings private. Existing completion, rescheduling and cancellation commands apply to the whole commitment. Follow-ups bound to external sends retain a single source.

A Home Assistant reporting watch uses one condition such as `sensor.grid stale 20m`. Omit hold and routine modifiers when editing. Preserve cooldown and expiry. A reported timestamp and a state change have different meanings.

## Named briefs

With `structuredBriefs`, render `message.brief` in place of its plain transcript. Use the local calendar day as written. Resolve an item by kind, ID and topic against the current workspace. Keep stale or unknown items as text. Hide only links already shown inline. Meeting links come from the current verified highlight. `updates` lists the notifications a line is about, so feedback can stand next to its text. It is missing in briefs from older servers and in lines that aren't about an update of a connected app.

`activeBriefs` contains the job ID, topic ID and kind of each unexpired running morning, meeting or preparation job. The inspector filters by conversation.

With `briefPlans`, the workspace lists recurring plans. Times use the server zone, days are three-letter lowercase English names and an absent nextAt means paused. Send `brief_status` with target, rev and status (pause, resume or delete). With `routines`, send `save_brief` or `preview_brief` with the destination topic as target and a brief object. Preview writes a labelled message, without push or model calls, and does not change the plan. A scheduled plan uses days and at. Change and meeting triggers omit both fields. For event triggers nextAt is a check, not a promised delivery. Editing requires the plan ID and revision inside brief. Editing preserves pause. An optional condition gates delivery. A focus can guide a recommendation but cannot authorize a write.

With `imageThumbnails`, an image can advertise thumbnailSize. Request `file.get` with thumbnail true and parts 0 through 5 until that byte count is reached. Validate each returned part, topic, file, size and thumbnail flag. These bytes are the image preview. The digest on ChatFile belongs to the original. Keep Quick Look and export on the original path.

With `multipleImages`, one `chat.send` can carry up to six images. Send the first as `file`, staged under the command ID as before. Send the others in `moreImages`, each with a fresh UUID as `id`, and stage its parts under that ID and the same topic. Every file in such a message must be an image. A retry repeats the same IDs in the same order. The committed message returns the first image in `file` and the rest in `moreImages`. Each has its own ID for `file.get` and for linking to a task. A server without this feature rejects the field, so offer one file there.

A message can point at its images. Write `[Image 1]` in `body` where the first image belongs, `[Image 2]` for the first one in `moreImages`, and so on. A client can show such a marker as a small preview if the message has an image with that number. Otherwise it is ordinary text. A message needs no markers, and an image without one still counts.

## Files to review

| File | Use |
| --- | --- |
| [openapi.json](openapi.json) | HTTP routes, path and query parameters, authorization, status codes, JSON bodies and the two WebSocket upgrades |
| [requests.schema.json](requests.schema.json) | Client input definitions, including 107 distinct work actions. Select the named definition under `$defs`. |
| [responses.schema.json](responses.schema.json) | Page, operation-specific results and their typed subobjects |
| [websocket.schema.json](websocket.schema.json) | Request union, result and error envelopes, text control frames and preview events |
| [vectors.json](vectors.json) | Synthetic valid and invalid wire examples for a language-independent test runner |
| [records-more.json](records-more.json) | A full, nonfinal records page that contains zero chat messages |
| [check.mjs](check.mjs) | Offline reference check using the backend’s existing development dependencies |

Keep the files together. All references are relative. OpenAPI operation IDs are stable client names. Each paired operation has an `x-websocket-method`. The success schema for that HTTP operation also validates the socket reply’s `result` after correlation. There is no second socket-specific domain model.

## 1. Connection model

1. Choose the owner’s server origin. Use HTTPS and WSS in normal operation. Allow plain HTTP only for explicitly configured local development. Never forward credentials across redirects or server changes.
2. Send a single `X-Waddleby-Contract: v1` header. Use a single `Authorization: Bearer <owner token>` header on HTTP and the upgrade. Store the token in the platform credential store. Keep it out of URLs, diagnostics, analytics and notifications. Current v1 uses a shared owner token. A push device ID is a delivery address and gives no access rights.
3. Open `/v1/chat/socket`. Once `ready` arrives, request history. A client without sockets can start with the same HTTP request and refresh while active. No platform needs push, voice, or a persistent connection for core messaging.
4. Bind local data to origin and returned `chatId`. Maintain independent drafts and message cursors per conversation. Main Chat uses the server’s chat ID. For Main Chat sends omit `topicId`. A topic send requires the actual topic ID. Keep `mode` equal to the current handshake value `codex`. It does not select a provider or API version.
5. If server identity changes, quarantine old pending work and offer draft recovery. Never replay into the new workspace. A new origin with the same ID also needs explicit owner confirmation before moving local state.

The UI should render local drafts while reconnecting. A typed draft, an unsent command, a committed owner message, an assistant preview and a completed reply have different lifetimes. Only server history establishes completion.

**Browser clients.** Use same-origin authenticated HTTP for initial sync, periodic refresh and every core command. Refresh on foreground and after reconnect. A browser WebSocket cannot set the upgrade headers used here. A future Web client can use a trusted same-origin adapter for the socket upgrade. Never put the owner token in a URL. No browser-specific authentication endpoint ships in v1.

## 2. Wire rules

| Concern | Rule |
| --- | --- |
| Identifiers | Generate lower-case, hyphenated UUIDs for caller-generated request and command IDs. Opaque identifiers, compound keys and calendar item IDs remain strings. Do not parse a display string to obtain identity. |
| Numbers | Preserve signed 64-bit integers for revisions, counters and sequence cursors. Use lossless JSON parsing where the native number type cannot represent them. Keep decimal prices as strings with their currency and basis. |
| Dates | Send RFC 3339 instants with an offset for actions requiring a time. Preserve calendar-only dates as `YYYY-MM-DD`. Use the plan’s day, end instant and IANA zone when changing priority. Convert device-local snooze choices to a single absolute instant. |
| Requests | Send one UTF-8 JSON object per message. Reject duplicate keys locally. Omit unused optional properties. Do not send invented extension fields or serialize a complete received entity as a command. |
| Responses | Accept added properties. Distinguish missing fields, false, zero, empty collections and explicit null. For example, watch `expires` and `last` can be null. Missing usage is unknown. |
| Unknown variants | Show unfamiliar read-only items conservatively. Disable an unknown action, proposal or unsafe state. Preserve the option to refresh or update the client. Never fall back to generic approval. |
| Limits | Ordinary JSON POST bodies and socket request frames have a 128 KiB ceiling. Account for envelope and base64 overhead. Message text is limited to 16 KiB, memory notes to 1 KiB and a voice offer to 64 KiB including JSON. Check UTF-8 bytes in addition to character limits. |
| Files | Originals are at most 8 MiB. Stage zero-based 64 KiB parts with the future message ID, or with the ID of the image in `moreImages`. Preview parts have a separate sequence. Verify size and SHA-256 on download. A staged part is not a posted message. |

The input schemas define the canonical subset new clients should emit. Server checks still decide eligibility, ownership, time windows, evidence freshness, file validation and business constraints. Schema acceptance alone never authorizes an action.

## 3. Transport and synchronization

| Client state or event | Required behavior |
| --- | --- |
| Opening | Wait for the literal text frame `ready` before the initial socket catch-up. |
| Sending | Write a text frame with `id`, `method` and `params`. Allocate a fresh ID per attempt. Keep the pending method with its ID for result validation. |
| Response | Exactly one of `result` or `error` is present. Correlate by ID, never arrival order. Ignore late replies to cancelled local waiters. A lost waiter does not cancel committed work. |
| `changed` | Mark the local view dirty. Coalesce refreshes and repeat if an invalidation arrived while the read was in flight. The frame carries no durable data. |
| `front`, `away` | Sent by the client as raw text once `ready` arrived, only with the workspace feature `presence`. Send `front` when the app is on screen and in use or the page is visible, also after each reconnect, and `away` when it no longer is. An older server closes the connection. See [Answers after leaving](#answers-after-leaving). |
| `heartbeat` | Liveness only. The server sends a heartbeat on a 15-second ticker. Do not advance a cursor. |
| `chat.preview` | Progress only for `replyTo`. Text is always empty. An absent phase clears progress. `activity` names the kind of source the turn looks at, such as `mail` or `calendar`, and never any content. Render replies only after commit. |
| `chat.preview.clear` | Clear all progress indicators. Also clear them on disconnect or identity change. Never use a preview as a receipt. |
| Loss or suspension | Keep drafts and unresolved identities. Reconnect with bounded backoff and jitter. Subscribe before reading again, then catch up from durable state. Check the current identity before replaying mutations. |

The control words are raw text, without JSON quotes. Parse other frames as JSON. Binary client frames and malformed envelopes can close the connection. An unknown method on an otherwise valid request returns a correlated error. The protocol is specific to Waddleby and has no JSON-RPC version property.

### Cursors and merging

- **Chat history** returns ordered messages. The default page size is 50 and the maximum is 100. Send at most one of `before` and `after`. Older pages advance from the first message sequence, catch-up pages from the last. Pass `scope` for one topic. `workspace=1` is accepted and has no effect. Apply `replyChanges` to older messages by ID and revision. Sequence gaps are expected.
- **Research results** in `workspace.scheduleActivity` can include `findings` while a valid report awaits delivery or `documentId` when the matching current edition is published. Scope by topic and schedule occurrence. Drop the preview when absent from the next snapshot. Viewing findings does not acknowledge a notification.
- **Research** exposes up to 24 search terms in `searchQueries`, up to 20 report citations in `sourceLinks` and up to 32 separately confirmed hosts in `visitedSites`. Keep each set with its schedule occurrence. A citation does not imply a page visit.
- **Message debug** uses `trace.get` or `GET /v1/chat/trace/{id}` on demand. An empty attempts array means there is no linked run. Attempt offsets start at the first attempt. Each step starts relative to its own attempt, in milliseconds. The optional input and output on the trace contain visible conversation text. Each step can include two string maps. MCP inputs include account and tool IDs, safe arguments and schema or result excerpts. Model rounds report token usage and estimated text API cost when available. Tool steps share the surrounding model usage and carry no separate token charge in the trace. Visible input and final reply are resolved on demand. Fetch an opened note only from the matching authorized revision. Do not cache its text across requests. Omitted duration means timing is unavailable.
- **Workspace** is a snapshot with its own watermark. Do not replace a newer snapshot with an older page. Connection health can refresh independently at the same version. Keep memory book versions and entity revisions separate. Loading a document edition must never roll back the current edition.
- **Workspace tags** save sending a snapshot again. With the feature `workspaceTag` each history page has a `workspaceTag`. Send it back in the next `chat.history`, on the same connection. If the content is the same, the page has `workspaceUpdate` instead of `workspace`: keep the snapshot and take over the new `version` and `connections`. Otherwise the full snapshot comes. Never read a missing `workspace` as an empty one. Forget the tag on a new connection, after a refused request, and whenever the server, account or stored snapshot changes. A client that sends no tag always gets the full snapshot. A server without the feature refuses the parameter.
- For **records**, expect 20 and send the last record ID as `after`. The projection can have an empty `messages` array. The Decision Lab uses its own `lab.next`. Stop a repeated or non-advancing cursor and refresh rather than looping. Its first page also has `since`, the screening `modes` used in the period and the `misses` behind `scorer.risks`.
- **Attention** is a filtered projection. A snooze hides a pending item on attention surfaces, not in its conversation. Key by kind and target. The server owns expiry and revalidates the original item. Clients may refresh at the next expiry. A later answer or withdrawal wins. Snooze never extends approval freshness.

### Prompts

A prompt is anything that waits for the owner. Chat, For You, Today’s Plan, Tasks, calls and notifications all show the same prompt by its ID. `version` belongs to its `kind`.

| Kind | What it is | Actions |
| --- | --- | --- |
| `question` | Pip asks something. `question` has the mode, the choices and later what was chosen | `answer` or `decline` |
| `approval` | An action in a linked account. Nothing has run | `approve` or `decline`. If `again` is set, `again` or `dismiss` |
| `elsewhere` | A coding agent waits in T3 Code. Only T3 Code takes the answer | Open its thread, or `dismiss` to stop showing it here |

| State | Meaning |
| --- | --- |
| `pending` | Waits for the owner. No other state offers an action |
| `running` | Approved and on its way |
| `done` | Confirmed. The only state that gets a check mark |
| `declined`, `expired` | Nothing ran. `declined` also covers a request that Pip withdrew. `result` says so |
| `changed` | What it was about changed first, or nobody could check. Nothing ran. `result` says what differs and can have several lines |
| `unknown` | It may have run. Say so, and never offer to try again |

Show `result` as it is, with its `links`. An unknown kind, version or state stays readable without actions.

**Where they come from.** Each `chat.history` page has `prompts`: everything open and what was settled recently. Replace the list on every refresh, even if the workspace version is the same. With `partial` the gateway did not answer. Keep the approvals you have, without actions, until a complete list arrives. `message.prompts` has what an older message asked. For the same ID the page is newer.

**Where they go.** Show a prompt at its `messageId`. An approval has a `groupId` instead, the owner message that led to it. Show it with the reply to that message, or at the end if there is none yet. Pending approvals of one group are one row that opens all of them. An approval without a group stands alone. The gateway forgets an approval a few minutes after it is settled, or a day later if the owner can ask again. Then it leaves the list. A settled approval stays longer while another one of its group is open.

**Opening an approval.** Read `prompt.get` first. Only this has `details`, and only while it is pending. Show `fields`, `edit`, `effect`, `exact` and the deadline as plain text. Turn Approve off if `exact` is missing or you cannot show a part. The server writes hidden characters out, such as `\u202e`, and then offers no `edit`. It refuses changed text that has one with `422 invalid_prompt`, so turn Approve off and say why. In a group, start without a choice for any action, so nothing further down is approved unseen. A deadline that passes on the device proves nothing. Say that it expired, never that nothing ran. A prompt never changes under its ID while it is pending, so what the owner saw is what runs. `410 prompt_gone` means it expired or was settled long ago.

**Warnings.** `warnings` says what is unusual about an open approval, found by fixed rules on the server. They can change while it waits, for example when an earlier request of the same message expires. What would run never does. Show the texts above the fields and mark the row. Never hide or shorten them, and do not turn Approve off. `details.fields` starts with a field labelled `Check first` that repeats them for clients that do not know `warnings`. Leave out that one field if you show them yourself.

**Deciding.** Send `POST /v1/chat/prompts` with a `commandId` and one entry for each decision. It exists only over HTTP, because an approved action can take 45 seconds. One request is one question, one coding agent or approvals of one group. Everything else is refused before anything runs, with `422 invalid_prompt`, or `409 prompt_changed` if one is no longer pending. Prompts you leave out stay pending. `approve` takes `text` only if `edit` was offered. No request can name a recipient, a tool or arguments.

**Asking again.** An approval that expired or changed can have `again`. Say plainly that nothing was done, show `result`, and offer **Ask again**. Send it as the only decision, with `action` `again`. The gateway makes a new request from the same arguments and reads everything around them again. The outcome names it as `next`, in the same group, and the old one leaves the list. Open it for review. It is a new approval with its own deadline, so never approve it in the same step. Without `next` there is no new request, and `result` says why. Two taps lead to the same new request. If the same thing was approved later and was done, or may have been, `again` goes away and `result` says so.

Offer **Remove** next to it, with `action` `dismiss`. That forgets the request and its text before the day is over. Group several expired requests in overviews such as For You.

The reply has one outcome for each decision. Approved actions run in the order in which Pip asked, and the first that is not done stops the rest. A stopped one is `changed`, and `result` says so. If the reply is lost, send the same request with the same `commandId`. It returns what happened and never runs anything twice. A receipt is never deleted, so a refused command stays bound to its content too. `running` means it is still on its way. `unknown` means nobody can tell anymore. The same `commandId` with other content is `409 command_conflict`.

A group causes one push. If something others wait for ends soon, one silent reminder follows, about an hour before or shortly before quiet hours. `remindAt` names the time. Do not add reminders of your own.

A push with `promptId` only says where to look. Check the chat ID, refresh and open the current prompt. Never put arguments, provider text or an action in a notification.

Closing a prompt decides nothing. A spoken or typed message can answer a question, never approve.

**Questions.** Choices have 2 to 6 labels of up to 200 characters with the IDs `"1"` to `"6"`. Start without a selection and always offer a written answer. Send `selections` in display order, `text`, or both. The complete answer with its labels must fit 4,096 UTF-8 bytes. A written answer that matches a label stays the owner’s own words. Once it is done, `question.selected` and `question.note` have what was sent, or `result` has a written answer. Keep an unsent selection and note on the device until the question is settled. A new kind of input needs a version, a readable fallback and valid, invalid and unknown examples.

### Replies and corrections

When `quotedReplies` is present, send `quoteId` on either form of chat send. Use the selected visible message ID in the same conversation. The returned `quote` includes an ID, sequence and an optional excerpt. Jump to the original by ID and sequence. An absent excerpt means the original may be unavailable. This association is independent of the assistant’s existing `replyTo` result pairing.

With `answerCorrections`, include the ID of the answered question as `correctionFor` plus the question message ID as `quoteId`. A correction is a new owner turn with a new command ID. Preserve the original and show a link to the correction. Never replay it as an edited decision. A question currently awaiting an answer is answered with a decision instead. A natural message may also resolve a clearly matched question in the same topic. Only the original owner text can become that answer. Approvals are excluded.

### Login codes

A message can include `loginCode` with a `code` and `expiresAt`. Show it with a way to copy it, and hide it at that time. The server deletes it then, so later reads omit it. Keep it out of caches, drafts, quotes, logs and notifications. The message body never contains the code and stays useful without it.

### Widgets

A message can have one `widget`. It is display data and carries no command or permission. Always show the words of the message as well.

- **Blocks.** Draw each type of block once and put them below the title. Skip an unknown type. If none is left, show title, status, `summary` and links. `forecast` and `trips` draw the whole card. `pictures` shows images the owner sent earlier. Load each `file` like any chat file, with its own `topicId`, show it whole, and enlarge it on a tap.
- **Values and times** are data. Format them for the device, show times in `zone`, and decide what is "now", "today" or past when the owner looks.
- **Links** name a target. Show the host of a web address unless `own` is set.
- **`source`** is missing on a view the assistant wrote itself.
- **In a call** replace an older widget that has the same `key`. Minimized, show `summary`. Give `text` to the voice.
- **`workspace.widgets`** has the newest state of cards that can change. Prefer it to the widget of a message with the same `key`.

For a date or a checklist, `question.input` is `date` or `checklist`. Offer a calendar for a date and submit it as a local Gregorian YYYY-MM-DD.

### Private reviews and decisions

Private checks and private reviews were removed from the server. It no longer lists `reviewControls`, never sends `investigations`, and answers `investigation.get`, `stop_worker` and the review commands with `work_changed`. The contract keeps these names for two more releases, so that older clients still work. Don’t build on them.

`decisionHistory` exposes optional owner-quoted reasons, affected work labels and up to six earlier versions per decision label. Earlier entries are historical context. Reviewing impact should prepare a draft for the owner in the same topic. Never auto-apply the proposed changes.

## 4. Mutation safety

Persist the original payload and its identity before the first send. On transport loss, a permitted fallback reuses that identity and payload. If the server has already committed it, the response can reflect newer state. Do not compare entire replies for byte equality. An explicit rejection or undecodable response is not permission to run the command a second time.

| Operation | Identity and recovery |
| --- | --- |
| Chat send | `commandId` becomes the owner message ID. Keep the IDs in `moreImages`. For HTTP, move chatId and mode out of the socket params and send exactly one quoted `If-Match` value, for example `"22222222-2222-4222-8222-222222222222:codex"`. Do not rely on a response ETag. Reuse the same topic, text and attachment. |
| Work change | `commandId` identifies the mutation. A retry reuses every field. The server checks a stored digest. A new user decision after a conflict gets a new ID. Request IDs used to correlate socket replies are unrelated. |
| Memory | Use note ID, book and version. Read back after uncertainty. Reconcile edits before submitting another change. There is no general work-command receipt for memory. |
| File part | Use file ID, topic, part index, preview flag and identical bytes for retries. Confirm the send separately. |
| Push | Registration updates device state. An empty token unregisters that device. Treat push as a hint and fetch the current item on open. |
| Voice | The optional WebRTC exchange has no durable command ID. Do not automatically replay an uncertain session creation. A delegated voice request is a separate chat send. |

### What rev means

| Client action | Source of the guard |
| --- | --- |
| `prioritize_today` | The plan item’s revision and offered move, plus the plan’s day in `at` |
| `snooze`, `unsnooze` | The current workspace version. `status` names the target kind. For the records group, target the chat ID. |
| `select_option`, `dismiss_option`, `restore_option` | Target the option ID and use the parent shortlist revision. |
| `choice_feedback` | The option’s independent `feedbackRev`. Restoring the choice clears project feedback. |
| `save_scenario` | Topic ID and budget revision. An edit additionally includes the scenario’s ID and revision. |
| `restore_document` | Current document revision in `rev`, earlier edition in `restore` |

**External actions require one explicit decision on the exact preview.** Keep the account, recipient, action and content visible. Do not reinterpret a chat answer, voice utterance, routine, memory or model output as approval. An approved action can still have changed before it runs. See [Prompts](#prompts) for an outcome that nobody could confirm.

## 5. Error contract

HTTP application errors use `{"error":"reason"}`. WebSocket errors add the correlation ID. The HTTP status is transport metadata. Keep the reason when one is available. A proxy response, failed upgrade or server shutdown may have no JSON envelope.

| HTTP | Representative reasons | Client handling |
| --- | --- | --- |
| 400, 413, 415, 422 | `invalid_window`, `invalid_body`, `json_required`, `invalid_message`, `invalid_work`, `invalid_prompt`, `invalid_memory`, `memory_full`, `invalid_voice_offer` | Keep editable input and correct the request. |
| 401 | `unauthorized` | Stop retries and request a new connection. |
| 401 | `sign_in_again` | Only a call keeps this browser session open. See [Web access](#web-access). |
| 404 | `voice_disabled` | Disable the optional feature. |
| 409 | `command_conflict`, `prompt_changed`, `work_changed`, `work_busy`, `memory_changed`, `memory_duplicate` | Distinguish ID reuse, stale evidence, busy work and duplicate notes. Refresh and retain drafts. Never automatically reapprove. |
| 410 | `prompt_gone` | Remove the prompt and refresh. |
| 412, 428 | `chat_changed`, `chat_precondition_required` | Recheck server identity and handshake before any further writes. |
| 502, 503 | `voice_unavailable`, `chat_unavailable` | Reconnect or refresh with backoff. Reconcile uncertain mutations. |
| Socket only | `unknown_method` | Use a known compatible route if supported, otherwise disable that operation. |

## 6. Development contract

Use the current v1 client and server together. Update the schemas, clients, tests and deployments together. HTTP 412 with `contract_mismatch` means the installation needs matching builds.

**Capability discovery.** An authenticated history read returns `capabilities` alongside `workspace` on both transports. Re-read on connection and after reconnect. Keep the handshake scoped to this server and chat. Ordinary command replies can omit it. The server checks every command independently.

| Field | How clients use it |
| --- | --- |
| `features` | Optional additive feature names. Unknown names can be ignored. |
| `contract` | Identify the matching bundle for diagnostics. Feature detection uses the fields below. |
| `prompts` | The kinds of prompt this server sends, each with its version. Show an unsupported one read-only. |


**Platform adapters.** Start with the same owner-token handshake on every platform. Offer per-device revocation in a separately negotiated authentication revision. Keep Apple push registration APNs-only. Android, Windows and Linux can ship core sync without push. Add provider-specific registration only behind a future capability. The call provider remains optional and never becomes a dependency of chat or approval clients.


## 7. Verification and release gates

From the backend directory, with the existing development dependencies installed, run `node contracts/client/v1/check.mjs`. To check the downloaded bundle in a fresh directory, use Node and the same two schema dependencies as the backend.

```sh
npm install --no-save --ignore-scripts ajv@8.20.0 ajv-formats@3.0.1
node check.mjs
```

The check compiles every named schema, verifies operation pairing and runs the supplied cases. It requires no configured account or service. Each vector identifies the schema group and definition, an expected validity flag and a synthetic value. Use the same vectors in Kotlin, Swift and desktop client tests. Use a lossless number decoder for boundary tests.

The published cases cover both transports, including rejection of incomplete prompts, invalid selections, quotes, private review revisions and inert panels. The independent Kotlin/JVM exercise uses HTTP and WebSocket against a disposable server. It includes a reconnect, paged reads, the same send across two transports, a quoted reply, snooze and restore. The consumer deliberately refuses external approvals.

## Managed connections

Treat connection IDs as opaque account routes. A web-managed route consists of a provider name, an underscore and 16 lowercase hexadecimal characters. Use the provider only for presentation. Never infer the account from a label, shorten the route on the wire. A provider can appear more than once.

The optional settings UI uses a separate password-authenticated browser session and the same-origin GET and POST /v1/settings endpoint. Its account changes require the observed group revision. It never returns account credentials. This administrative endpoint is independent of device pairing and chat synchronization.

## Device pairing

Parse the scanned or copied text as `WB1|origin|code`. Only accept an HTTPS origin or a loopback HTTP address on the same machine. Reject user info, query strings, fragments and non-root paths. Show the destination for confirmation. POST the code component and platform to `/v1/pair` with the v1 contract header. Reject redirects. Never put the code into logs, URLs or the outbox. Save the returned token in platform secure storage after validating the chat handshake. Codes expire after five minutes and are consumed once. After an ambiguous failure issue a new code. Existing device keys survive restarts. Revoked keys receive HTTP 401.

The settings client issues a code with `POST /v1/settings/devices` using `{"action":"issue","origin":"https://waddleby.example.org"}`. The returned `qr` is a base64 PNG containing the same text as copy and paste. Keep it out of logs, URLs, backups and analytics. Only offer the mobile QR for a reachable HTTPS address. Scanning fills the connection form. Show the destination before connecting.

## Connector configuration v1

The [OpenAPI operations](openapi.json), [request schemas](requests.schema.json), [response schemas](responses.schema.json) and [examples](vectors.json) are shared by web and future native settings clients. Device chat credentials cannot authorize settings. Obtain a settings session with the password and send it as a bearer token. Read `GET /v1/settings` and render the provided `groups` in both initial setup and later settings.

Each group supplies an ordered `form.fields` array, a form revision, an account revision, redacted entries and current readiness. Place advanced inputs in a disclosure. Render labels, options, hints and placeholders as plain text. Do not execute provider markup, load remote forms or guess an unsupported field type. Support text, multiline, secret, URL, boolean toggle, number, string list and single-select fields. Keep types when submitting. A select sends the option value. A list sends a JSON array. A secret is write-only. On edits omit a blank secret to retain it. Re-enter secrets when changing the destination.

Send `POST /v1/settings` with the service key, `rev`, `formRev` and a flat `entry` containing only the declared keys. Include the existing entry ID on edits. To unlink, send `remove: true` and just the ID inside entry. Expect 204 for a saved change, or 200 with a sign-in URL for delegated consent. Reload after the callback. Refresh stale forms on 409, retain unsent edits on 422, and stop offering a provider that disappears. Never persist a draft containing credentials.

The gateway supplies v1 configuration forms for deployed MCP presets. OAuth configuration stays on the host. Credentials never appear in settings responses. Each linked account has a distinct opaque route. The gmail, calendar and drive services share one Web OAuth client and callback, with independent grants for new links. Compose owns model and project key configuration.

Use the password session for `GET /v1/settings/gateway` and `POST /v1/settings/gateway`. Discover from the current account revision, then save the complete tool mode map with the returned revision. A discovered or changed tool starts blocked. Only verified read tools accept `allow`. `ask` creates a pending request in interactive chat. The owner can approve or deny the opaque review ID once without resubmitting arguments. Pending reviews survive a restart until their original expiry, which is between ten minutes and 24 hours. An interrupted submission becomes unconfirmed. Treat transport errors and unconfirmed outcomes as uncertain. Never repeat the call automatically. Scheduled jobs see only allowed reads on enabled accounts. Polling requires an additional opt-in and a supported tool. On save, optional `fast: true` starts one hour of minute checks, false cancels it, and omission keeps the existing expiration. Disabling polling clears the override. Read `fastUntil` and per-route `pollStatus` from the gateway account. Show `lastSuccess` only after a complete scan, and treat `nextCheck` as an estimate. Backoff and provider limits take precedence over fast mode.

### Linked apps

Each `apps.setups` entry declares `authorization`. For `oauth`, open the paired server’s `#settings/connectors/<service>` route in the browser. For `login`, the authenticated web editor shows a single-use sign-in flow; paired devices only show profile status and link to that editor. For `pending`, keep the profile inactive. No application keys or Slack login grants travel to paired devices. A gateway account with `fixed: true` supplies its permitted operations without discovery. Save changes with the displayed revision.

Paired devices read `apps.list` or `GET /v1/chat/apps`. The page’s `apps.settings` indicates whether web management is available. Each entry in `apps.items` has an opaque ID, service, title, symbol, account label, total tool count, allowed read count, approval count and polling flag. Optional fields carry live event status and an account warning. The separate `apps.setups` projection describes deployed configuration screens and profile summaries. It never includes raw channel selections. The same page carries `linked`, as in the settings snapshot, for paired devices. Open the authenticated web editor at `#settings/connectors/{service}/{profileID}`, omitting the last segment for a new profile.

A v1 form may declare a symbol, a local icon, a warning and an initially selected toggle with `defaultOn`. Respect explicit false values. With `authorization: login` or `pending`, saving only stores preferences. Only an active server binding can enable tools or events. Do not count a saved profile as a linked account.

The blocked count is total tools minus reads and approvals. Include accounts with polling off. Do not expose endpoints, arguments or credentials. Permission changes require a separate settings session.

A linked app’s optional `issue` and the settings account’s `accessIssue` report `sign_in`, `denied` or `service_disabled` from recent calls. Discovery alone never proves access. For gateway discovery errors, distinguish provider denial (403), expired authorization (424) and provider failure (502). A successful account request clears the warning.

## The shared browser

An installation can include a browser that the owner and the assistant share. `GET /v1/chat/browser` says whether it does. Open `/v1/chat/browser/socket` only while the owner looks at it, because it starts Chrome.

- Each window has an owner and a driver. Show both. Send input only for a window whose driver is `you`. `take` moves control to the owner and stops the assistant in the middle of what it does. `give` hands a window of the assistant back to it. A window of the owner is never handed over, and neither is one where they entered a password or code.
- Draw the assistant’s cursor and an outline from the `box` of a step. Draw them over the picture, never into the page. Keep the page in a frame of its own, so nobody takes its buttons for yours.
- `jobs` of a message are the jobs that stand under it. Draw each as a card while it goes on, and leave a small entry only for one that stopped or failed. Prefer the newer state in `browserWork` of the workspace.
- `session` marks the message with the result of a job. Its body is the complete result, with tables and links. Never shorten it, and offer a way to open the session. `browsed` marks an earlier message that only has a summary. The report is in the session.
- Several jobs can run at once. `run` of a window names its job. A job can have up to five windows, which are its tabs, and `current` marks the one it works in. Name each by its site then, and show the state of the job once. Show the state, `said`, `question` and `form` of a job beside its window and on its card. `messages` of a job hold its own thread, which stays out of the conversation. Send the owner’s words with `POST /v1/chat/browser/runs/{id}/message`.
- A job with a `form` waits for the owner. Show the site, what the form already contains and the words on its button in a view of your own, never as part of the page or the chat. Send the values only to `POST /v1/chat/browser/runs/{id}/form`. Don’t store them, and clear them when the view closes. The assistant never gets them.
- A card stays one card from start to end. Show `title`, and below it `doing`, or `step` without it, with the site. `doing` is only a description. Never let it stand in for what a form says. Use `tint` behind the words. With `private` show a lock instead of the picture. What the job needs stands in the same card. `decided` is the last decision, in one quiet line.
- On the card, name a form with its `button`, `summary` and `site`, and open the whole form before the owner can confirm. With the feature `browserDecisions` they can decline it there: `POST /v1/chat/browser/runs/{id}/decide` with `decline` and its ID. A job with `expired` offers `again`. Both get 409 if the job changed meanwhile.
- `choices` and `dialog` replace parts that Chrome draws outside the page. Answer with `choose` or `answer`.
- After a lost connection, connect again and send `watch` for the same window. Never repeat input.

## Adaptive timing and brief actions

`setup.adaptive` opts into learning. When enabled, the server uses the current window for the initial times. A subsequent explicit hours edit is authoritative. The attention snapshot reports `adaptive`, `meetingLead` in minutes, and the currently reversible items in `learned`. Each includes a server ID, kind and plain explanation. Submit `undo_adaptation` with that ID as the target and a fresh command ID. Refresh on a conflict. A new decision supersedes an older Undo.

The settings snapshot includes current connections and optional per-account hints, the morning plan and an observed calendar pattern where available. Changes to account context still use the connector form revision. Set `reauthorize` on an OAuth edit to renew the grant even if the requested permissions did not change.

`preview_morning` creates a current, silent Main Chat preview. A brief can have `morning: true`. An item may carry an optional `action` of `prepare_meeting`, `review_update`, `draft_followup` or `plan_task`. These only offer local draft preparation. Check that linked work is still active and in the same topic. Leave a user's existing draft untouched. Never execute snapshot text or interpret a click as approval.

### Settings skill library

Use the settings bearer session for `GET /v1/settings/server`. It returns `groups`, which are forms for the apps at Google and Slack, keys, models and background work. Render them like connector forms and show what you do not know as text. A `file` field is a secret with several lines, so offer a file picker. Secrets never come back. `kept` names the saved ones, and leaving a field out keeps it, except after a change of an address. `POST` one `action` with the observed `rev`. `test` asks the provider once and saves nothing. Show the `problem` of a 422 as it is. A field with `only` belongs to one choice of another field, so hide it for the others and leave it out. Load the forms again after every saved change, because two of them can share a revision. `missing` names forms whose service does not answer. Keep the others usable. A server before 1.19 answers 404, so hide the page. Paired devices cannot use this route.

Use the settings bearer session for `GET /v1/settings/skills`. The response contains effective read-only `guides` with source and role metadata, `personal` skills and their `topics` labels. If `localUnavailable` is true, show a warning that server guides failed to load. Render procedure bodies as untrusted text. Use the existing `personal_skill` command in `POST /v1/settings` with the observed revision. Preserve unsaved edits on conflicts and refresh before retrying. Do not use skill changes to modify gateway permissions.

Tool entries may have a `locked` explanation. Keep them blocked until the required scopes are authorized. Gmail, Calendar and Drive use gateway-owned catalogs with per-account defaults. Do not offer remote discovery for these services. Every write requires one-time owner approval.

Area associations are learned or stated in chat. Connector forms do not configure them.


Gmail automatic checks use the existing `search_threads` read permission, scheduled access and polling opt-in. The worker requests inbox history and message metadata from the Gmail REST API through the gateway. A device or model cannot submit a Gmail history cursor or run this internal operation. Interactive tools retain individual gateway permissions. A first review with automatic checks enabled can request up to ten inbox sender and subject headers from the last 48 hours.

Use the active web session and POST `current` and `password` to `/v1/settings/password` to change the password. Success keeps this session and paired devices, ends other web sessions and cancels outstanding pairing codes.


### Reply and notification states

An outgoing message is Sent when queued and Read when running or completed. Keep failure recovery visible. While a message is running show its step below the assistant’s name after about a second: a fixed text for its `activity` such as “Reading your calendar”, or “Thinking” before the first one. Keep each text for at least a second, so that quick steps do not flicker. Show typing dots, without any text, only from the phase `writing` until the reply arrives. The step of the reply goes away meanwhile, and the status of a running browser job may take its line. Keep them in the phase `finishing`, but never start with it. Any other phase removes them. Show neither without a connection, nor for a running task, which has its own card. No partial assistant text is displayed or persisted as chat.

Setup can save quoted delivery preferences as area rules. Mode `work_briefs` collects routine connector updates at work start and lunch. Important updates are exempt from this batching, subject to quiet hours and explicit rules. Mode `work` holds routine items outside work hours and `personal` holds them during work. Important updates are exempt from both. All of them can be changed with a versioned set_attention command.


## Live voice

Show connecting until the initial `session.started`. Use this instant for the call timer and duration. The optional `VoiceAnswer.greeting` is sent once using `session.instructions.append` after session start and audio readiness. Skip it after speech, interruption or disconnect.

With the `managedCalls` feature, create the ID of the call record first and send it as `callId` in the offer. If the answer has `managed: true`, the server is connected to the same session and does the following:

- It reads the transcript of both sides, turns each delegation into a request and sends it to the owner's agent.
- It returns every reply, and the result of research that the call started. Later words never cancel a result. Only a correction or a cancellation of the work does.
- It reconnects by itself and never repeats a request or a result.
- It ends the call at the provider when the browser session that started it ends, or when the device is removed. A call from a browser also ends after 61 minutes. The page ends it after an hour and says why.
- After a restart it ends the calls of browsers, because their sessions are gone. It continues a call of a device until the same limit, or until any device is removed or the password changes.

The client then ignores `session.delegation.created` and sends no replies to the voice. It still sends what only it knows: the greeting, open questions, cards on screen, and when the camera starts or stops. It still uploads the call record under the same ID. Without `managed` the server could not connect, so the client handles delegations as described next.

Submit an explicit spoken delegation as `chat.send` or its HTTP equivalent with `voiceRequest: true` and a stable command ID. Keep the original conversation and the same flag on retry. The server answers it with the model and priority of a call. It grants no new access. A completed reply can be read back on the originating active call. Never replay a stale result over a later turn.

With the `callRequests` feature, also send `callId`, the ID of the later call record. A retry must repeat it. The owner message returns it. Show these messages and their answers with the call, not in the conversation. During the call that is the running call, afterwards the message whose `id` is the `callId`. Keep these in the conversation:

- a failed request, so its Retry stays visible
- an answer with a higher `seq` than the call message, because nobody heard it
- a pending approval, a login code, and an open question unless the running call shows it
- everything, while the call has neither ended nor a stored record

Link the topics, documents and scheduled work of the answers from the call message.

A call is a conversation of its own. Its requests run beside whatever is typed in the chat, and neither waits for the other. A call reads the conversation it started in, and Main Chat as well when it started in a topic. That conversation learns only the recap and the answers listed above. The call message appears where the call started.

An open question from the call can be answered on screen or by voice. When one appears, send its prompt and choices once with `session.thinking.append` and a null `delegation_id`, so the voice can ask it. The voice delegates the answer as an ordinary `voiceRequest` with the `callId`. The server records only the caller's own words. If they are exactly one choice, it selects that choice. This also reaches a question that the call put in another topic. When a question closes, send its answer the same way, so the voice does not ask again. Approvals stay on screen.

On a commitment, `checkOnly: true` means the time in `dueAt` is an automatic check-in. Changing the time explicitly clears the flag.

Live calls greet the caller by default. An explicit **Wait for me** suppresses the opening. Once connected, assemble input and output transcript deltas in speaker turns, ignoring duplicate event IDs. On hangup, POST the ordered text to `/v1/chat/calls` with a stable call UUID, the main chat ID, the original optional topic, elapsed seconds and millisecond offsets. Maximum 1 MiB, 8192 turns. Repeating an identical upload succeeds. Reusing its ID for different content returns 409. Never upload microphone bytes, previews or device-only dictation.

With the `callPictures` feature, a call can keep up to 6 pictures in any 60 seconds. No video is recorded.

- **Upload** each picture with `POST /v1/chat/calls/{id}/pictures`, during the call or after it. Use the ID of the later call record. Repeating an upload succeeds. A receipt with state `deleted` means the picture is gone for good, so stop retrying. To replace a picture within a full minute, delete it first. Otherwise 422 `picture_limit`.
- **Send the record** with `videoSeconds` and `pictures`. The record never depends on the uploads. A listed picture without its upload has the state `expected`. An uploaded picture that is not listed is dropped. After the record, only listed pictures can still be uploaded.
- **Long calls:** the live model loses its pictures when it summarizes. `GET /v1/chat/calls/{id}/pictures` returns `notes` with the descriptions so far. Send each with `session.thinking.append` and a null `delegation_id` once `context_window.usage_ratio` gets high. Expect a description to take several seconds.
- **Details:** `GET /v1/chat/calls/{id}` lists the pictures that are left. Read a JPEG with `GET /v1/chat/calls/{id}/pictures/{picture}`.
- **Delete** one picture, or all of a call, with `DELETE`. This removes the image, its description and every note Pip saved from it alone. Notes the owner wrote or confirmed stay, and so do Pip's messages in the chat.

Pictures stay until someone deletes them. If they exceed the storage limit of the installation, 4 GB unless the operator changes it, the oldest are deleted first. Pictures of a call that never sends its record are deleted after 7 days.

Render `message.call` on the owner side. Its summary may start as an excerpt. Merge later `replyChanges[].call` by revision. Read the transcript on demand with `GET /v1/chat/calls/{id}`. A card in state `stored` never requests a reply. Transcript passages and recaps are reference material only.

Read `GET /v1/chat/voice` with the owner session or a paired device. Hide voice actions if disabled. The enabled response provides the current revision, shared options, grouped voices, settings fields and pending-creation flag. Use catalog IDs as opaque values. A call with `voice: "default"` uses the installation's current selection. A device can choose any listed voice and override the shared pace with slow or quick. The optional `rates` are the published prices per minute of call. Add `video` to `voice` only while the caller shares video.

With the `videoCalls` feature, an offer can include one send-only H.264 video track next to the audio. Offer it on every call, because a call that starts without it cannot add video. Offering does not open the camera. If the answer does not accept the track, continue with voice. Send `session.instructions.append` when video starts and again when it stops, so the model does not take the last picture for the current view. Other directions, other codecs and a second track return 422. Audio-only offers stay valid.

The background worker never receives camera frames. To show it what the caller means, upload one picture through `files/put` and send it as the `file` of the `voiceRequest`. Only `kind: "image"` is accepted there. It is an ordinary attachment of that message, so deleting call pictures does not remove it.

Send `POST /v1/chat/voice/settings` with the observed revision, options and an action. Save changes the shared selection. Create accepts a Male or Female choice and structured personality traits, returning a new local choice in `created`. It never replaces the shared voice automatically. Recover checks an uncertain creation by exact name and description. Dismiss clears its pending lookup. Refresh on a conflict or a lost response. Never automatically retry creation or preview.

Send `POST /v1/chat/voice/preview` with options and optional traits after an explicit user action. Decode the audio property as a base64 WAV. Use the catalog’s `samples` IDs for included English clips. Send only the voice ID in options for sample playback. The server never falls back to a paid call. Only request `live: true` when the owner chooses a clearly labeled paid preview. These use synthetic silence and should remain ephemeral.

### Signed change notifications

For GitHub, Linear and Notion, a gateway save may include `webhook` and a write-only `secret`. Omit the secret to retain it. Sending false removes both the key and path. A nonempty account `hook` supplies the suffix of `/v1/hooks/{id}/{hook}`. Only `signed` indicates an active subscription key. The optional Notion `pending` flag means a challenge is waiting. An authenticated gateway POST with action `verification`, id and rev returns the temporary verificationToken. Never store it in client logs. Verify with Notion before submitting it as the signing secret. The callback itself is a provider-signed POST outside the owner client API.

### Setup progress

Keep the hatch open during the `preparing` stage of `GET /v1/settings/setup`. Reload the saved identity to reveal the final color. Open Main Chat when preparation finishes, including when the stage is already `introduction` or `apps`. A slow server allows early entry after 30 seconds. An optional `workspace.setupTurn` matches phase-only socket events for the private introduction or welcome review. Use it only for Main Chat activity, clear it with the next workspace snapshot and never render the setup prompt. Final replies arrive through ordinary history. The owner-only `GET /v1/settings/setup` endpoint reports job status for diagnostics.

### Main Chat learning and recovery

Resolve `workspace.learning` against current global notes and Main Chat personal skills. Receipts are newest first, limited to 100. Hide removed or unavailable targets. Never display learning in topic inspectors. A note's `lesson` distinguishes episodes, corrections, preferences and opportunities. For episodes `recalledAt` is when the owner shared the experience, which may differ from when it happened.

A failed schedule occurrence can expose `failure`, `retries`, `completedParts` and `totalParts`. Only offer retry when `retryRev` is present. Send `retry_research` with the run ID as target, retryRev as rev and a new command ID. Reuse the same command ID only for transport recovery. Stale revisions fail closed.

### Linked reports and reviewable routines

The workspace returns up to 120 recent `reports` from the last 90 days and their `matterNodes`. Join each issue and person by node ID. Group by cluster inside the same topic and kind. Phases describe source claims, never approval or verified completion of an owner commitment. The newest report appears first. A duplicate still belongs in history. Use `matter_node` with target and rev. The label status sets title, link names the peer ID in answer, and separate detaches that source. These are owner operations.

For each `routineIdeas` entry show the source excerpts, editable detail, cadence, destination topic and first run. Use `routine_idea` with target and rev. Status dismiss needs no other fields. Daily or weekly status requires the exact reviewed answer and a future RFC 3339 at. Reuse the same commandId on retry. Scheduling uses the normal recurring task policy, cancellation and permissions.


### Project management and interactive documents

The owner sends `manage_project` with the topic target, work revision and status `start` plus the private goal as title, `pause`, `resume` or `stop` without title, or `research` plus an explicitly approved public question as title. Never copy the private goal into that question. Show `managedPaused` when true. Pausing preserves the goal and milestones, and cancels pending delegated research. The topic contains the optional `managedGoal` and `milestonesPlanned` flag. The existing project review publishes any prepared step. A new milestone is an ordinary open task. It never constitutes evidence of completion.

A fetched document can include `tables`. Each sheet has header cells, rows and a zero-based `first` line index into the editable Markdown. Fall back to the document body when no editableBody is present. Only edit the current revision. Apply changed rows by their original indices and send the entire result via `edit_document`. Sorting and filtering do not change source order.

For Hybrid meetings the Mac sends a reviewed UTF-8 .txt attachment with kind `meeting` and the recap title in body (one line, up to 240 characters). Use one command ID for all staged parts and retries. The limit is 192 KiB and 12,000 newlines per submission. No preview, audio, quote, OCR, voice request or clipping is allowed. Ordinary text files retain the 32 KiB excerpt limit. Keep on Mac never calls this endpoint.

The isolated recap turn has no tools or prior conversation. Only the server writes the validated summary and linked notes document. A commitment references the exact nonblank line of the submitted part. The recap is a draft for human review. A promise needs an exact excerpt from a selected nonblank line and an attributable speaker. Only reviewed, attributed commitments become local reminders. Meeting files cannot be used as task inputs. The text can be downloaded by paired clients using the normal file route.


The workspace field `knowledge` contains up to 120 recent evidence edges with endpoint IDs, observed date, proof, confidence and optional owner feedback. Do not combine endpoints by name. Send `relationship_feedback` with the edge ID as target, its current rev and status `correct` plus an answer, or `hide` or `undo` alone. Undo returns to the recorded evidence. Reload on conflict.

### Device availability

The optional `push.register` availability is `active`, `busy` or `idle`. Omit it to opt out. Refresh while in the foreground. Active or busy hints expire after 150 seconds and never authorize access to device data.

### Answers after leaving

When the owner asks something, leaves every app and the answer arrives, the registered devices get a notification. The client only says whether it is in front, with the control words `front` and `away`. The server notes every ten seconds that an app in front still answers its ping.

The notification waits 25 seconds. It is dropped if an app was in front in that time or if the same turn already asked for an approval. A question that failed rings the same way, unless it was tried again. Its notification has the ID of the question. Quiet hours and the rules of each area apply. Without the `presence` feature on both sides nothing changes. Presence never authorizes access and is stored as one time, without a device.

### People, focus and workflows

Workspace `people` is a derived directory of confirmed identities. Send `contact_note` with profile target, rev and optional answer (up to 320 characters). Omitting answer clears the note. Reload on conflict. Invitation details do not imply attendance.

`today.focus.taskId` identifies a focus suggestion already represented by a task block. A commitment or assignment can win even when blocks exist. Show it separately and keep it out of task controls.

The optional `today.capacity` object has `known`, `free`, `needed` and `blocks`. Durations are minutes. A missing start has no reserved time. Send `task_duration` with block ID as target, block rev, `estimate` or `finish` as status and 5 to 240 minutes as an integer string in answer. Finish completes the task. Read Today again after either change.

An approval can have `workflow: true`. Workflow reads require a decision even on accounts that normally allow that read. A dependent review expires with its earliest required source. A terminal failed chain reports `failed`. An `interrupted` chain still requires a stop decision.

A `draft` is a proposed plan, never a running grant. Send `workflow` with `accept` against the draft ID and revision with owner-reviewed steps as answer. `pause` withdraws the pending review. `resume` prepares the same step again. `revise` replaces only the current instructions on a needs-input or interrupted step that never issued a review. Send the complete revised detail as answer. Stop can discard a draft or end a running chain.

For `workflow` start, target an active project with its work rev. The answer is a JSON string encoding two to six ordered objects. Copy account (id), revision and a tool from that account’s actions in `apps.list` and include detail (up to 320 characters). The workflow revision token is opaque. An explicit owner choice can bind a step to an existing task using both `taskId` and `taskRev` for a tool listed in the account’s `writes` array. Never preselect this option. Only a confirmed write can complete the task. The server rechecks its revision and prerequisites at approval. Referenced receipts must still be available before approving a dependent request. The owner approves each step separately. Workspace `workflows` reports the latest chain per topic with zero-based current index. Stop targets the workflow ID and rev, without answer. Reuse command IDs after lost acknowledgements. Starting a new chain is a new decision. Never automatically repeat steps from a stopped plan.

### Login art and Meet imports

The enrollment response separates password creation (`create`) from completion of initial preparation (`hatched`). The locked client can choose its artwork without receiving a name, color, setup answers or individual job states.

A paired Mac may POST `/v1/settings/meet` with its device bearer and v1 header. Supply an exact Meet account ID from `apps.list`, the meeting code, a fixed RFC3339 instant inside the call and `read: false` for status. Wait for `ready` before sending `read: true` with the same inputs. Only the latter may include text. Both paths require their own Always allow rule. Never change accounts on failure. The response is transient until the owner saves locally or submits the existing meeting attachment. Separate scheduled account grants control automatic recaps.

### People and transcript events

Only the owner settings session may POST `/v1/settings/home`. `list` returns every device of one Home Assistant account with the current choice. `save` replaces the whole choice and needs its revision. In `mode` `all`, which every new account starts with, the whole home is shared for viewing and control, including what is added later, except for the areas, devices and entities in `except`. An account from before stays `selected` until its owner saves `all`, so show what that shares first. In `selected`, `devices` lists everything that is shared. `read` shares the state, live changes and history of a device. `control` also lets Pip propose actions, each with its own approval. Everything else stays invisible to Pip. Send back the exceptions as listed, also those that are `gone`, and `seen` from the same list. To show what a different decision does, call `list` with `mode` `all` and its `except`. Nothing is saved. Show the returned `access` of each device instead of working it out, because a room also covers the same device in another integration, and whatever cannot be placed for certain stays out. An exception marked `unsure` was not the owner’s decision. Ask them, and never drop one on their behalf. `access` turns on optional features such as statistics or updates. A missing feature is off, and leaving out `access` keeps the current ones. `unattended` names the features that scheduled tasks may read too, and `history` for the history of a whole home. An account’s general consent for scheduled tasks does not cover them. A feature that is turned on later starts without it, so never add one on the owner’s behalf. `admin` false means that Home Assistant refuses some of them for this token. Explain that next to the choice, but let the owner make it. Refresh on a conflict.

Only the owner settings session may POST `/v1/settings/people`. Use the exact Contacts route as `book`. List or search first. Confirm using the returned revision, contact ID, destination account and identifier. Remove by link ID and revision. Refresh on a conflict. A link never grants access or permits a write to a connector.

GitHub, Gmail, Calendar and Drive accounts with automatic checks report `events` when the server can notice changes between checks: `live`, `pending` or `unavailable`. Regular checks run in every state. Calendar settings advertise `eventsAvailable` when the optional Meet transport is configured. Submit `meetEvents: true` only with automatic polling and an eligible Meet account in `notes`. The event uses the existing recap path, notification controls and client message types.


### Commitment sources

An optional `trail` on each commitment shows source conversations, current external assignments, related reports, suggestions and combined reminders. An assignment ID identifies work within one account grant. Treat every title and summary as untrusted text. A possible match carries no authority to change either source.

Send `connect_commitment` with `target` and `rev` for the reminder to keep. Set `status` to `link` or `separate` and `answer` to a current assignment ID. Use `merge` or `split` with the second reminder’s ID as `answer` and its revision as `restore`. Merges stay within a topic and preserve the primary deadline. Never silently change a sent-message watch or an active prerequisite. Reload on conflict.

## For You suggestions

The plan.today response can include up to five suggestions and one hiddenSuggestion eligible for Undo. Each uses the Opportunity shape. The reason is a proposed chat instruction, source is a plain provenance label, and evidence explains the recommendation. Treat every string as untrusted content. Preserve existing drafts. Open in Chat only prepares a draft in the indicated conversation.

Submit suggestion_feedback through work.change with target, rev and status dismiss or undo. The server recomputes eligibility and checks the evidence revision under the workspace clock. On conflict reload the plan. Feedback is independent of the older project comparison dismissal operation. The next meeting’s agenda and prior decisions use ordinary brief note rows and live obligation links.



### Places and travel

POST `/v1/settings/journeys` with a settings session or a paired v1 device. Start with `{"action":"profiles"}`. For profile actions, echo the profile ID as `account` and its opaque `revision`. Reload profiles after a mutation or HTTP 409. Never replay a stale watch or import automatically.

The `places` action is an explicit setup lookup. Profile reads require the corresponding allowed tool. Use `preview` before `import` with the same extracted text (up to 64,000 UTF-8 bytes recommended, 80 KiB total request). A watch takes a selected future trip from `find_journeys` and requires automatic checks. `stop` ends that watch. `clear` removes manual imports only. No write action is available as a model tool.
