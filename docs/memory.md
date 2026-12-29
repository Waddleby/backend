# Conversation profiles and memory

## Try it

In Main Chat, send `/remember I prefer direct trains.` In a trip topic, send `/remember We need room for two bicycles.` Open Pip’s profile and choose **Memory**. Switch from **Global** to the trip and check that the two notes are separate. You can also save an eligible message from its context menu. The editor opens in the message’s notebook.

| Intent | Example |
| --- | --- |
| Save a preference | `Remember that I prefer direct trains.` |
| Save globally from a topic | `/remember --global I prefer quiet hotels.` |
| Correct an exact note | `/correct I prefer direct trains. => I prefer the cheapest fare.` |
| Forget an exact note | `/forget I prefer the cheapest fare.` |
| Give a self-contained request | `/private Translate this sentence into German.` |

The first four commands run locally when recognized. A direct save with no category goes into General. Corrections keep the existing category unless you choose another one in the editor. Use the pencil in **Memory** when exact wording is uncertain. A partial match can put several notes and their derivatives on hold. With `/forget` it also hides the earlier conversation from Pip. Confirm what should remain active. Owner changes do not wait for a model. A current-message-only turn still goes to the model and stays in chat. It omits prior exchanges, workspace data, memory and action tools. It stays out of later automatic history and reflection.

After a successful save the reply shows the number of notes added and the number proposed for review. Select the count to see the linked notes and review suggestions. Only current notes with the original wording can appear. The counts stay with that reply when notes change later. Reads, rejected writes and duplicates add no counts. If the notebook is full, the reply still arrives and a second message lists what was not saved.

## Routing a profile

On first use, the chosen purpose goes to the global assistant role in IDENTITY.md. The optional text appears as an owner message in Main Chat. An isolated model turn sees the name, the starting role and the supplied text. Only verbatim, non-overlapping passages can be filed from setup. A later message waits for a separate turn. Setup text is excluded from later automatic history and reflection. The original message stays visible in chat.

In ordinary chat, Pip can propose changes to several sections in one reply. Use the receipt to review each proposed addition. It remains inactive until confirmed. Changing an assistant role never renames the assistant or changes access. See [the file layout and editing procedure](../deploy/profiles.md).

## Notes from Main Chat

In Main Chat, Pip rewrites a casual message as short notes that make sense outside the conversation. It keeps every condition, exception and number, and saves unrelated preferences separately. “Look up my days off yourself, and don’t ping me then unless it’s critical” becomes a note about checking the calendar and one about interruptions. With the ChatGPT plan provider, a reworded note must also quote the part of the current message it rests on. The agent checks that quote and drops the note if the words came from anywhere else, such as a calendar or an email. Notes from a topic and notes for one area stay verbatim. Under Supporting messages the owner can compare a suggestion with the original wording.

Rules about when to interrupt belong in Delivery. Sorting updates, connector investigations and briefs read that section and not Conventions. A Delivery note from Main Chat is active immediately, while profile sections such as Conventions wait for review.

When the owner is away longer than the calendar shows, Pip saves the extra days in Delivery and the note expires after the last one. A correction to today’s mode ends at midnight, so it cannot cover a later day. The note informs the assessment of incoming events. It does not change the calendar or how the server classifies that day.

## Topic conversations and global notes

Pip chooses the section in the save_memory call. The subject is the choice being made. For example, a rule for choosing flights belongs to Travel even when the exception mentions hotel costs. A preference for a hotel near the airport belongs to Lodging. The server enforces the section allowlist, evidence, scope and review status. A note never grants permission to pay or perform another external action.

A topic save stays local unless the agent requests global scope. For a standing preference, the server checks the full current owner statement, including qualifications, against a conservative first-person preference filter. For a mixed answer, Pip can record the one-off decision under Project and propose the complete lasting clauses separately in Global under Core. A partial quote cannot become an active global subject preference. The automatic save still requires the whole statement. Numbers, prices and times stay out of the suggested excerpt. For a personal fact such as a home city, only a verbatim excerpt may enter Global as a suggestion for review. Suggestions stay out of recall until the owner confirms them. The app records the source topic. File contents, poll choices, assistant questions, private turns and earlier conversation text cannot authorize a global save. For explicit control use the global command above or edit Memory.

## Questions on the side

`/btw` in the web client opens a panel beside the conversation. A question there reads the same history, memory and allowed connector reads as a normal message. It is offered no action, connectors refuse anything set to Always ask, and the worker discards an answer that contains a proposal.

Questions and answers live in `side_questions`, an unlogged table outside `messages`, so they never reach history, search, the learning review or another prompt. Closing the panel deletes them and stops an answer in progress. Otherwise they expire an hour after the last question. The result stream keeps an answer for up to ten minutes, and a database dump taken while a panel is open contains it. **Keep in chat** copies one exchange into the conversation. From then on it is ordinary history.

`/btw` differs from `/private`, which hides history and memory from the model but stays in the chat.

## When facts change

When the owner asks Pip to remember something, the fact can end, replace an older one or add to what is already saved.

- **A fact ends.** Pip saves “I’m in the Basel office until 29 March” with that last local date. The note expires at the end of that day and the usual fact applies again. The date can be up to a year ahead.
- **A fact is replaced.** For “I work from Bern now”, Pip saves the new fact and pauses the outdated note, along with anything derived from it. Pip must open the outdated note in the same reply and can only replace notes in the current conversation’s notebook. The new fact stays in the section of the note it replaces, so it is active immediately. A paused note shows **Needs review** in Memory. The owner can confirm it to bring it back. Otherwise the server removes it after 30 days.
- **A fact is added.** “I also work from Basel on Fridays” fits with what is already saved, so Pip pauses nothing.

A note with an end date takes priority over a lasting one until then. Between two conflicting notes the later one applies.

## Change a note or forget it

Changing a note keeps the conversation. Forgetting it hides the conversation from Pip. The owner still sees everything either way.

| What the owner does | Earlier messages, search, summaries, documents and meeting notes |
| --- | --- |
| Reword or correct a note, in the editor or with an exact `/correct` | Pip keeps them. The new wording is valid. |
| Change the role, style or habits, or return the reply style to its defaults | Pip keeps them. |
| Confirm a note, change its category or accept Pip’s shorter wording | Pip keeps them. |
| A note is paused because Pip replaced it or a `/correct` matched only part of it | Pip keeps them and stops using the paused note. |
| A note is paused because a `/forget` matched only part of it | Hidden at once. Confirming the note later does not bring them back. |
| Forget a note, or remove a role, a profile detail or written instructions | Hidden. |
| Clear a field with the owner’s own words in the account or reply style form | Hidden, although the rest of the form stays. |
| Move a note to another area, with or without new wording | Hidden. |
| Decline a suggestion that was never confirmed | Pip keeps them, and does not suggest it again from the same messages. |
| Forget a suggestion together with its source | Hidden. |

**Why.** Until migration 177, rewording a note hid the conversation too, so that its old content could not return through old messages. One corrected address or a shorter reply style then cost Pip the decisions and documents of every topic. On 29 December 2026 the owner chose to keep the conversation, knowing that the old wording can still appear in it. Somebody who wants the content gone forgets the note. That rule did not loosen.

**The corrected note wins.** The server stores when a note was last reworded, never what it said before. Every prompt that contains the conversation also gets the current wording of reworded notes as `correctedNotes`, with that time and the number of messages the owner has sent there since. Without this Pip could not tell which messages are older, because the exchanges in a prompt carry no dates. The newest corrections come first, up to 2,048 bytes. `correctedNotesMissing` counts those left out, and in Main Chat names the areas of corrected notes that it may not show, so that Pip looks them up or asks. A call starts without any notes. Its recent messages from before a correction carry a mark, and the voice asks Pip before it repeats a fact from them. Memory search returns the time as well. Pip does not suggest something on the same subject from messages that came before the correction. A reply in progress starts over when one of its notes changes.

**Forgetting reaches back.** Rewording a note removes everything derived from it. The new revision remembers which notebooks the earlier wording had reached. Forgetting it later hides the messages there too. Forgetting a global note applies to every topic, including its working documents, meeting notes and relationships. To hide the previous wording as well, forget the note and save it again. `/forget` with an old wording finds no note, so Pip names the changed one instead.

**One definition, and one mark.** The SQL function `agent_sees` decides which message an agent may still use. Everything a turn leaves behind belongs to a message: a document, a decision, a comparison, a worker, a browser session. Queries that put such things into a prompt ask that function. The other half happens when a message is written. If it rests on hidden input, it is marked and stays out of later prompts, although it is newer than the boundary. The mark passes on from a question to its answer, from the answer to a worker or a browser session, and from there to the report. `TestPromptSources` lists every part of a prompt and every kind of search. It fails for a new one until somebody decides what forgetting does to it, and `TestForgettingDatabase` plants a fact in each part that has to be hidden.

Messages, summaries and the search views still compare the boundary themselves, for speed and because they predate the function. Moving them to `agent_sees` one by one is the next step.

**What happens to work in progress.** A reply that started before starts over. The owner gets the answer to a question from before, and Pip cannot use that exchange later or save a note or a booking date from it. Open questions are withdrawn and open browser sessions stop. An approval from before that settles later tells Pip only how it ended. The transcript of a running call loses the lines from before, and the record of a call that spans the moment stays with the owner. The voice itself remembers what it heard until the call ends. Private workers and their reports are cancelled, and a follow-up held for the next brief is dropped. Suggestions that wait for review go too if they rest on hidden messages.

**Declining is not forgetting.** The owner decided on 29 December 2026 that declining a guess hides nothing. The server keeps only the IDs of the messages behind it, so that Pip does not offer it again. A new message can support it again. Apps from before this change send `forget` for both, and the server reads that as declining when the note is an unconfirmed suggestion. **Forget the source too** in the apps, or a typed `/forget`, hides the conversation.

**What stays.** The owner decided on 29 December 2026 that tasks, reminders and promises stay, because they were set up on purpose. The same goes for the project page with its goal, status, budget, alternatives and links, for workflows, watches and research that was ordered before, and for data from connected apps. Pip can still read their text.

**Conversations hidden earlier stay hidden.** The old boundary was one number for each notebook. It does not say whether an edit or an erasure set it, and a later edit overwrote the position of an earlier erasure. Restoring could reveal something that was forgotten, so migration 177 leaves every boundary in place. A global note forgotten before the upgrade hid messages in all topics, and documents and relationships only in Main Chat. That does not change either. To hide them too, forget any global note after the upgrade. Older decisions, comparisons and filed records that such a boundary should already have covered are hidden from Pip after the upgrade.

**Rollback.** A binary from before migration 177 refuses the newer schema. Going back means restoring the database and content backup from before the upgrade together. That also restores notes forgotten since then, so forget them again. Boundaries are never lowered, but messages kept by a rewording after the upgrade have none.

If the worker cannot accept a note, for example because its date has passed, Pip gets one chance to correct it. The worker saves nothing from the rejected attempt.

## What the model receives

Ordinary prompts contain bounded recent conversation and workspace context. The worker includes a bounded profile in the workspace, selected from owner-confirmed notes. The current topic takes precedence over global style. The maximum is eight complete entries and 3,072 UTF-8 bytes of note text. The assistant role and voice come first, followed by other eligible notes. Global role, voice and conventions may follow the owner across topics. Background and core notes load automatically only in their own conversation. Lookup remains available separately within the usual scope. Area, sequence, expiration and dispute checks apply.

The assistant name comes from the synced identity. Voice signaling uses the name only. A private worker callback can use the owner's voice preferences. Private messages, research and delegated worker prompts receive no automatic notebook entries. Attachment analysis gets no profile. [Reworded notes](#change-a-note-or-forget-it) accompany the conversation wherever a prompt contains it. The message trace records profile labels and revisions. Before committing, the worker checks references again. If one is stale, the turn starts over. A recovered response must also match the input fingerprint.

Outside setup, profile suggestions from save_memory need confirmation. A private review may propose additional preferences through the existing review process. An operator can [edit a private Markdown checkout](../deploy/profiles.md).

 Memory commands are excluded from history. A provider can receive a fact that already appears in ordinary conversation or a source document independently of memory.

- `memory_search` selects one authorized notebook and a term or category. PostgreSQL applies book, category, revision, visibility and expiry restrictions before ranking or pagination. It returns up to four rows with opaque references, dates, category and provenance. Notes that match a term include their text and count as opened. A category alone lists notes without text.
- `memory_read` opens one current revision that was listed without text in the attempt or explicitly granted by a parent. Reads use request and reply over NATS. The worker checks the current lease and records the reference and whether it was opened. Search terms and note bodies stay out of that receipt.
- A missing result does not prove that a preference is absent. Expired or superseded facts cannot be used as current evidence. The worker checks opened references again before commit, including recovered results.
- Current instructions override topic constraints, which override general preferences. Explicit owner information takes precedence over tentative inferences. No saved text can approve an external action.

Main Chat has global access. Topic conversations can look up their own notebook and global preferences. A private worker starts with no notebook access. A parent can pass an exact excerpt and a narrowly bounded grant. Child grants are subsets. Sorting updates and connector investigations can request delivery preferences. Briefs can also consult agenda preferences. Briefs start with up to eight stated global Communication and Delivery notes, because their language, length and tone have to fit. The same visibility checks apply, and editing or forgetting one withdraws a brief that is not delivered yet. Event notices and scheduled follow-ups get the Communication notes the same way, for language, length and tone only. Delivery notes stay a search, because they decide when to interrupt. If such a note changes while a follow-up runs, nothing is sent and the same follow-up starts again without it, at most three times an hour. Public web research has no notebook. For the full map see [role selection](../deploy/agents.md).

## Earlier in a conversation

A prompt holds at most the last 15 exchanges. With **Learn my routine** on, Waddleby also keeps up to twelve short points about what a conversation settled before its last eight exchanges. It works after ten quiet minutes, once at least twelve new messages have left that window, and one conversation at a time. A long history starts with its latest 200 messages.

Each point cites the messages it rests on. The points stay in their conversation and never reach `/private` questions, the learning review or other topics. Notices, briefs and other messages Pip sent by itself are left out. If a covered message is withdrawn, the summary is ignored and rebuilt. That includes the message a reworded note came from. Forgetting a note deletes the summary along with the older history. Pip treats the points as leads and searches for the original before quoting it.

`search_context` first returns entries with the exact text or every word. If there are none, it returns the entries that share the most telling words, so a question in other words still finds its subject.

## What Pip can learn

When learning is enabled, a private review (`dreamer`, on the memory settings `owl`) goes through eligible idle conversations on a two-day cadence. It can suggest a durable preference in any language from a single exact owner statement, or infer a pattern from distinct examples. Each suggestion requires confirmation. An active project keeps its own suggestions. Main Chat can use explicitly flagged and recently consulted topic evidence for broader patterns. Closing a project requests an immediate review of visible material. If no transcript review runs, a separate review of eligible saved notes can still carry a verbatim, low-risk preference forward tentatively for three months.

The review compares two consecutive seven-day periods for the conversation under review. Counts include explicit ratings, corrections, confirmed and declined workflow steps, approved and dismissed routines and suggestion dismissals. Recent feedback can trigger re-evaluation of eligible requests on the next idle cycle. The server rechecks the counts before accepting output. A count alone cannot justify a taught preference, skill or schedule. The owner reviews each proposal. To reverse an accepted change, forget the note, pause or delete the personal skill, or cancel the routine. Separate feedback and workflow counts measure observations, without claiming that any particular change caused the difference.

Main Chat can use `search_context` with kind `people` for a specific person named in the owner’s current request. A unique name is required to return a private note and up to six recent facts. The server rechecks that contact before committing, including after a restart. A second matching name, an unlink or a change to the disclosed facts invalidates the result. Merely mentioning a name does not automatically add the private profile to the prompt.

Use the pencil to confirm, revise or decline a suggestion. The app distinguishes inferred and owner notes. Confirmation makes it your own explicit preference. Review the wording before confirming.

## Design references

The earlier design drew on [OpenGrokBot](https://github.com/nickylin/OpenGrokBot/blob/main/README.md), [Rakazo](https://rakazo.com/docs/memory/) and [OpenBot](https://open.bot/changelog). Waddleby reads note text from [private files](../deploy/content.md) after checking visibility in PostgreSQL. The role implementation uses the existing NATS connection for individual reads. It needs no embedding service.

## Privacy and recovery

Each installation has a single owner. Devices with the owner token share the notebooks. Owner-facing API history can include complete notes for the requested books so you can edit them. Model access follows the narrower rules above. Each notebook currently permits 32 active notes, up to 1,024 UTF-8 bytes each and 8 KiB for the encoded list. PostgreSQL stores notebook membership, revisions, source links, grants and read receipts. Backups contain private data.

Edits and erasure replace the reference, invalidate dependent memories and retire affected worker grants. Erasure and a change of area also set a history cutoff that excludes earlier exchanges from future prompts. In global memory it covers all topics. See [the rule for each action](#change-a-note-or-forget-it). Original chat messages, already delivered summaries, documents, provider data, previously submitted requests and backups have independent retention. Removing a note does not erase those copies. A held source ID prevents a late reflection from restoring it.

Connector investigation mode `sources` searches a bounded set of local snapshots. The separate `history` opt-in includes matching excerpts from up to 50 eligible Main Chat owner messages after the history boundary. Private turns, memory commands, calls, topics, historical messages saved without a reply and assistant messages are excluded. A short-lived connector observation is separate from owner memory.

A write uses the version the editor opened. Conflicting changes require a refresh. Replaying the same owner command cannot recreate an erased note. The [API guide](../deploy/chat.md#owner-memory) covers scoped edits over WebSocket and HTTP fallback. Run `sh deploy/chat-test.sh` to exercise these paths on synthetic data.
