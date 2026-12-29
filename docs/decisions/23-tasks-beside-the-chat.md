# 23 · Tasks beside the chat

**Decided on 29 December 2026.** One message for an answer, silence under a minute, a Task for anything longer, and at most three at once in the whole installation. A Task may ask for approval by the same rules and with the same cards as the chat. It ends after 20 minutes, which is a first guess.

## The problem

One conversation has one running turn. While Pip works on something long, a new message changes that work or waits behind it. After about two minutes the turn fails, whatever it had found. A running installation had no chat turn over 45 seconds among the last 37, so this is rare. It matters because the limit also keeps the owner from asking for bigger things.

## Decision

**A Task is the same run, moved out of the conversation's way.** Nothing starts again and no second agent takes over.

1. After 45 seconds the worker checks under the clock lock that everything the owner wrote has reached the run. Then it gives the run a lane of its own and frees the conversation, in one transaction.
2. The run goes on with the same connection, reads and rights, and doesn't notice. No model is asked and no message is written.
3. When it is done, its answer appears as a reply to the original question, and the Task closes by itself.

The first draft let the model write a title and an interim sentence. The owner's own words are the better title, and nobody wants a message that only says "I'll look into it".

| Topic | Rule |
| --- | --- |
| How many | Three moved runs at once in the whole installation. A fourth stays in its conversation, still without the two-minute limit, and new messages join it as today. A moved run frees its ordinary place, so other work goes on |
| How long | 20 minutes for each run, up to 40 tool calls instead of 12, 60 steps, and a size of 200,000 fresh tokens. A cached token counts a twentieth of a fresh one and a written one five times as much, as in the plan. At any of these limits the model gets no more tools and answers with what it has |
| Speed | Standard tier from the move on, because nobody waits in front of it |
| Which work | Chats and topics. Research and browser jobs have their own rows already and get no second one. Calls and side questions never move |
| What the owner sees | One card under the question, the same component as a browser job: the owner's words in one line, the current step below. Stop is inside. It says nothing under Pip's name while a new answer runs there |

## Who gets a message

Pip sees every running Task of the conversation with the owner's words and when it left. Main Chat also learns that something runs in a topic, but not what was asked there.

- A new message is an ordinary turn. If it belongs to a Task, Pip passes the owner's own words on with `pass_on`. That uses the way a message joins a running turn today: finished reads stay, unsaved changes are decided again. Only text can be passed on. For a message with a picture or document the tool refuses in code and Pip says so.
- If it is unclear which Task is meant, Pip asks.
- If the Task ends in that moment, the turn starts again and reads its answer.

**The rule that no reply ignores the latest message then holds for each run.** A chat turn must have seen every message of the conversation. A Task must have seen every message passed to it. The check stays where it is, under the clock lock before anything is saved. Calls already work with such a narrower check.

## Changes, approvals and privacy

- The run keeps exactly the rights of the turn it came from: its conversation, accounts and tools. A Task from a topic never reads another one because it became a Task.
- It may ask for approval, because the owner asked for this work directly. The request stands at the Task and under Needs you. This differs from [decision 18](18-always-on-tasks.md#what-stays-the-same), where a task turn cannot propose an external change. Tasks that wake up by themselves keep that limit.
- Notes, tasks and reminders are saved with the final answer, after the existing version checks. If the chat changed the same record meanwhile, the answer is saved without them and names each one in the exact words that were prepared. Doing minutes of work again would cost more than asking, and the next turn can make them after a yes.
- Such changes are saved only once every newer message of the owner in the conversation has an answer, because it can be "no, don't save it". The answer waits for a moment while the chat works on one. If that one failed or takes long itself, the answer comes without its changes and names them. With two long questions at once, the older one can lose its changes this way. That is the price of never saving over the owner's head.
- A request for approval rings at once after the move, because it can end before the run does.
- A question ends the run, as in the chat. The owner's answer starts the next turn in the conversation.

## Endings

| End | What happens |
| --- | --- |
| Answered, nothing open | The answer is in the chat and the Task closes. This replaces "only the owner closes a result" for these runs |
| Answered, approval or question open | The Task closes too. The request stands with the answer and under Needs you, as after any turn |
| Failed, stopped by a restart or out of time | The question shows that it failed, with Try again, also if the owner has written since. Nothing repeats by itself |
| An answer that has not seen a correction | It is not sent. The run starts again in the conversation with everything |
| A change with an unknown outcome | It says so and is never repeated |

**Notification.** An answer rings if the owner was in an app when asking and in none after it. A failure rings too. Quiet hours and the rules for each area apply.

## Building it

Each step is useful alone and can be reviewed alone.

1. **Notification** when an answer arrives after the owner left the app. It needs no Tasks.
2. **Backend:** the lane is `chat_entries.conversation`, as for calls. While a run is beside its conversation, that is its own message ID. `task_inputs` holds what the owner wrote for it. The two-minute limit of chat turns ends here.
3. **Apps:** the card, and Stop.

Rolling back leaves finished answers intact. Runs that were moved end as failed, with Try again.

## Tests for real harm

- A message during a moved run: the chat answers it, and the Task does not end with it unseen if it was passed on.
- A crash after the move: never two answers, and the question can be tried again.
- Two Tasks and one correction: only the right one gets it.
- Stop during a pending approval: nothing is sent.

## What we leave out

- **A second agent that starts silently.** It would read everything again and know less than the first.
- **"I'll look into it" as a first or interim reply.** The step already says what Pip does.
- **Moving after a guess of the length.** The clock is right more often than a model's estimate.

## How to tell it works

Count moved runs, how long they take, how many end as failed, and how many corrections go to the wrong Task (the owner repeats or stops). If fewer than one run a week moves after a month, stop after step 2.
