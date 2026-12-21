# 17 · Reconsider existing projects during conversation

**Implemented.** A project can become actionable between visits to its topic. Main Chat may recognize a relevant change and send one small, attributed update. A public search is a separate decision. No timer scans idle conversations.

## How other assistants handle continuity

- [OpenGrokBot](https://github.com/nickylin/OpenGrokBot#readme) documents a coordinator for group conversations, per-bot memory, mentions and visible `message_bot` handoffs. Its public README describes explicit routing. Automatic relevance detection in a personal chat is a Waddleby design choice.
- [OpenClaw session tools](https://docs.openclaw.ai/concepts/session-tool) distinguish context sent between sessions from delivery to an external channel. A handoff into an active run is labeled data. Waddleby preserves attribution and avoids creating a synthetic owner message.
- [Hermes memory](https://hermesagent.com/docs/user-guide/features/memory) pairs compact persistent facts with on-demand session search. Waddleby carries a limited project summary into each eligible turn and leaves the original conversation in place.
- [Letta dreaming](https://docs.letta.com/configuration/memory) can consolidate lessons after completed steps or context compaction. Waddleby makes the relevance decision during the existing interactive turn, so an incidental update costs no second classification call.

## Which changes matter?

A Japan travel project needs dates for a flight comparison. “What is a Zen garden?” shares a theme but changes no constraint. “We can now fly April 5–12” in a conversation about holiday leave resolves the blocker. The relevant update is the date range. A lunch in the same message has no bearing on the trip. If two projects fit equally well, skip automatic forwarding.

Reconsider the useful next step even when the owner never asks to start research. Preserve a decision as a note if no new work would help. Use the existing initiative, quiet hours, cancellation and spending limits for a justified search. A correction can update a pending brief while keeping its schedule ID and due time.

## Boundaries

Automatic cross-conversation updates flow from Main Chat to one eligible active topic. Topic conversations stay scoped to that topic. Scheduled jobs, delegated tasks and incoming notes cannot initiate forwarding. A note never authorizes an external action. The model decides whether a fact is relevant and safe to summarize. The server enforces target visibility, revision, size, transactional delivery and the one-destination limit.

See [conversation updates](../../deploy/chat.md#conversation-updates) for wire fields and context limits.
