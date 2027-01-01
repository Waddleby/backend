# 18 · Show all ongoing work in one list

**Implemented.** The owner should be able to ask one question, "what is Pip doing for me?", and get one answer. Before, that answer was spread over several records, screens and stop buttons.

**Changed on 1 January 2027.** Private workers and grouped private reviews were removed, so the list no longer contains them. The text below describes the decision as it was made.

## What we had

Waddleby already has the hard parts: durable work, exact approvals, event intake, quiet hours, private workers and recovery. The gap is that nothing ties them together.

| Finding | Where |
| --- | --- |
| Ongoing work lives in eight kinds of record, each with its own states: tasks, commitments, schedules, web monitors, home watches, private workers, workflows and background tools. | `chat_tasks`, `chat_commitments`, `chat_schedules`, `topic_monitors`, `home_watches`, `agent_jobs`, `workflows`, `program_runs` |
| Only some of them can point to a task. Monitors, plans and requests can. Commitments, schedules, watches, workers and workflows have no `task_id`. | [migrations](../../migrations/) 004, 050 and 053 |
| Any non-empty reply finishes a task. If the reply asks nothing, the state becomes `done`. Nothing compares the reply with the request. | `finish` in [worker.go](../../chat/worker.go) |
| A task gets one turn per run. It can ask the owner and continue after the answer. It cannot decide to keep going, or to sleep until Tuesday and look again. | `startTask` in [actions.go](../../chat/actions.go) |
| A private worker can do that, with `wait_for_change` and `sleep_until`. The owner sees only "worker · waiting" in Activity, without a name or a Stop button. | [delegate.go](../../chat/delegate.go), [activity.go](../../chat/activity.go) |
| Cancelling a task ends its turn and its open questions. It cannot reach related workers or follow-ups, because they have no link to the task. | `modifyTask` in [actions.go](../../chat/actions.go) |
| A message sent in a conversation while its task runs is fed into the task's turn. | `steerable` in [runtime.go](../../chat/runtime.go) |
| The same item appears in several places. The web fixtures show "Summarize the lease" in Tasks and in Activity, and one question in the chat, For You and Activity. On Apple, the Tasks page can show more than ten kinds of section, including documents and delivery rules. | [tasks.js](https://github.com/Waddleby/app-web/blob/main/src/workspace/tasks.js), [activity.js](https://github.com/Waddleby/app-web/blob/main/src/workspace/activity.js), `ServerTasks` in the Apple app |

Migration 001 already had one ledger for this, `commitments` with `next_check_at`, `stop_condition` and `checkpoint`. The chat service never adopted it. Only the old `broker` fixture writes to it.

## How other assistants do it

Neither OpenAI nor Anthropic publishes its task schema or scheduler. The first two rows come from their documentation, not from their code.

| Product | Owner's view | What runs underneath | Lesson |
| --- | --- | --- | --- |
| [ChatGPT dots](https://learn.chatgpt.com/docs/dots/tasks-and-memory) | One conversation. **Activity** lists work as a title and one sentence. Each item opens to a dated **Progress** timeline. Recurring work is in a separate **Scheduled** view. | A dot decides when to pause and wake. Background agents report to it. A delegated task gets its own thread with selected context. Proactive research has read-only tools. Auto-review checks consequential actions. | Copy the sentence and the timeline. Avoid its controls: [Pause, stopping a task and cancelling a schedule](https://learn.chatgpt.com/docs/dots/controls#stop-work) are three separate actions. |
| [Claude Duet](https://support.claude.com/en/articles/17631495-get-started-with-claude-duet) | A **Tasks** tab shared with the assistant: active, saved for later and history. Items that need input stand out. Finished files go to **Make**. | A cloud computer, checks of connected apps every few hours, and routines. While an approval waits, it finishes other parts. It [closes tasks it can see are over](https://academy.claude.com/tutorials/use-claude-duet), and the owner can reopen them. | Let the owner hand over a responsibility ("keep my invoices paid on time"), not just a job. Close with evidence and allow reopening. |
| [OpenDuet](https://github.com/CopilotKit/OpenDuet) | Ready for review, Needs input, Failed, Working, Resolved. | A task row stores no status. Each read [derives it](https://github.com/CopilotKit/OpenDuet/blob/main/openbot/server/src/openduet/task-store.ts) from the work queue, approvals and questions. The task has its own thread. | Derive the state. A stored copy drifts. |
| [Hermes goals](https://github.com/NousResearch/hermes-agent/blob/main/apps/docs/content/en/user-guide/features/goals.md) | A goal card with turn count, pause and resume. | After each turn a judge returns done, continue, wait, needs user, needs external or blocked. There is a turn budget and an optional contract of outcome and verification. | End every turn with an explicit verdict. Write down what "done" means. |
| [OpenClaw](https://github.com/openclaw/openclaw/blob/main/docs/automation/index.md) | Editable automations with run history. | It moved its special heartbeat into ordinary jobs and stopped inferring follow-ups from conversations. Suggested reminders are saved only if chosen. | One mechanism for waking. Offer inferred work and let the owner accept it. |
| [OpenMausBot](https://github.com/milind-soni/OpenMausBot/blob/main/docs/plans/2026-09-02-goal-mode-v2.md) | A goal card updated in place, and one inbox. | Its goal plan parks a goal when a bot is busy and resumes it later. Before that, busy counted as failure and a restart lost the goal. | Busy is a reason to wait, never a failure. |

OpenAI reports that GPT‑6.1 Terra [misreported a blocker in about 8% of coding tasks chosen to provoke it](https://learn.chatgpt.com/docs/enterprise/dots-security). A model saying "done" is therefore a claim that needs evidence.

## Decision

Derive one list from the existing engines. The first draft of this record made `chat_tasks` the parent of everything, with a link on every other table. That needs a migration of five engines and a second copy of the truth for each of them. A list that is computed on every read gives the owner the same answer, cannot drift and leaves the engines alone.

### The owner's view

**One list.** Tasks has two groups, by whose move it is.

| Group | Contains | Row says |
| --- | --- | --- |
| Needs you | A question, an approval, a failure, a due commitment, or a result nobody closed yet | What to decide or read |
| In progress | Work that runs, waits for a time or a reply, or repeats | What is happening, and when Pip looks again |

To do and Closed are folded below. The badge on For You counts the rows in Needs you plus approvals for connector tools, which have no task.

**One sentence per row.** Pip writes it when a turn ends. A title names the goal, never the outcome: "Get Lake Hotel's confirmation", because "Lake Hotel confirms the booking" reads as done.

**One page per item.** From top to bottom: the state or the open approval, when it is done, Progress, and a field to tell Pip something. The field sends an ordinary message to the item's own conversation. On a phone it replaces the chat's field while the item is open, so a message cannot go to the wrong place.

**One compact card in the conversation.** It stands under the reply that started the work and updates in place. An approval card offers Review, never Send, because the exact account, recipient and content must be on screen first.

**One Stop.** It acts at once, because Reopen undoes it. Only where the engine cannot resume, for a one-time schedule, a monitor, a private check or private reviews, the client asks first. There is no Pause for one item. Pause all stays.

**What moved.** Activity is a log of runs, sources and usage. People, relationships and grouped updates are in Settings → Linked. The Apple Tasks page no longer repeats documents, files and delivery rules.

### The list

`workItems` in [work.go](../../chat/work.go) is a pure function over the workspace snapshot and a few private facts. Tasks, requests, commitments, schedules, monitors, private workers and private reviews become the same `WorkItem`. Home watches stay in Home Routines, and briefs in their own settings.

- A question and the task it belongs to are one item. See [prompts](19-widgets.md#prompts) for everything that waits for the owner.
- A pending question replaces the state of its task or private check. Neither appears twice.
- A private check that failed stays under Needs you until the owner closes it. Before, it left the list without a word.
- Each item carries complete commands for stop, reopen, check, done and start. A client sends one as it is and never learns which engine runs the item.
- `work.get` reads the page from the same function, so a page cannot offer an action the list does not have.
- Closed keeps the 30 most recent items.

### Honest endings

Every task turn can end with one tool, `settle_task`. [settle.go](../../chat/settle.go) decides whether to accept what the model claims.

| Claim | Result |
| --- | --- |
| done | A result under Needs you. It counts as confirmed only when `done_when` is set and the quoted proof appears in the reply. Otherwise the page says "It isn't confirmed that this is complete." |
| wait | The task sleeps until a time in the future. The dispatcher wakes it, and the owner can check earlier. |
| continue | The next turn starts, if the notes changed and turns are left. |
| blocked, or a claim Go refuses | Needs you, with the reason. |
| nothing | An unconfirmed result. Never done. |

The proof check only shows that the owner can see the claim. It does not make the claim true. A task has six more turns after an owner request, then it asks. Only the owner closes a result.

### The data

[Migration 158](../../migrations/158.sql) adds what done means, the notes for the next turn, the outcome, the remaining turns, the next check and the owner's acceptance to `chat_tasks`, a `task_log` with short owner-visible lines, and `stopped_at` on schedules so a stopped routine can start again for 14 days. Results from before the migration count as accepted.

### What stays the same

- Every external write needs approval of the exact action. A task turn cannot propose one. It asks, and the reply in the conversation proposes it.
- Quiet hours, initiative, one active turn per conversation, and no blind retry of an unknown outcome.
- Log lines contain no prompts, tool arguments or worker reports. A line whose source message was erased is not shown.

## What we left out

- **Waiting for a reply or signal inside a task.** A task waits for a time. Replies are tracked by commitments, as before.
- **Stop across engines.** Stopping a task ends its turn, checks and questions. A reminder or monitor that started in the same conversation is its own row with its own Stop.
- **A separate lease for task turns.** A task still takes its conversation's turn, so a message sent there while it runs steers it. A second turn could change the same records, and nothing yet shows that owners need it.
- **Editing a draft in place on the web.** Decline it or tell Pip what to change.

## How to tell it works

Measure how many finished tasks the owner reopens, how often a result stays unconfirmed, how many tasks use up their turns, and turns and tokens per finished task. Six turns is a guess until that data exists. Consider a second model that judges `done` only if reopened tasks show a need.
