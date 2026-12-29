# 21 · Approvals that wait

**Decided on 29 December 2026.** An approval used to expire after ten minutes. An owner who was away found expired cards. Now a request waits for up to 24 hours, and shorter where time matters. The [table of limits](../../deploy/connectors.md#how-long-an-approval-waits) is part of the connector guide.

## Why it was ten minutes

No decision record gave a reason. These are the reasons the code and the guides imply, and what answers each of them now.

| Reason | Answer |
| --- | --- |
| The subject can change while the card waits | The gateway reads it again after the decision and before the write. If something differs, nothing runs and the card says what. A request it could not compare keeps ten minutes |
| A version from Google or a result of a workflow step is only good for a while | Existing documents wait 12 hours, because Google keeps a revision for 24. Workflow steps keep ten minutes |
| Permissions can change | A changed account or permission ends its open requests within a second. The check is repeated right before the write |
| Private arguments sit in the database | They stay until the decision or the deadline, at most a day, and are blank after that. This is a real cost. Encrypting them with a key next to the database would not help against a stolen backup of both |
| A restored backup shows a request that was already sent | Every request remembers the database it was written in. A restored one is ended before anybody sees it, and our own dump does not contain any |
| Someone else could use an open session | They could ask for a new action anyway. See [trust boundaries](../threat-model.md#review-and-recovery) |

The [old target design](../../ARCHITECTURE.md) wanted no timer at all for approvals from a chat, only a fresh check. A deadline stays, because a forgotten request should not surprise anyone a week later.

## The rule

**A request may wait only if the gateway can notice that its subject changed, or if it has none.** A new kind of action starts with ten minutes. It gets more once [recheck.go](../../gateway/recheck.go) can read its subject.

## What we left out

- **A setting for the time.** Nobody has asked for one, and a longer limit for a lock would be a mistake that is easy to make.
- **A repeated sign-in or Face ID** for sharing, deleting and updates. It would help against a stolen unlocked phone, the largest remaining risk. It is an idea for later.
- **Reading remote MCP servers again.** Their answers have no fixed form. A comparison would report changes that are none.
- **Approving from a notification.** The exact request has to be on the screen.
