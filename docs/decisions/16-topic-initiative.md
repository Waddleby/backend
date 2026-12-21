# 16 · Plan background work when creating a topic

**Implemented.** Choose one next step while the goal, owner's constraints and relevant context are available. A topic may be a place to keep notes. A checklist item may belong to the owner. Elapsed time and a task title alone cannot distinguish these cases. The old idle scan could also lose a constraint from the conversation when turning a title into a search.

## Lessons from other assistants

- [ChatGPT Pulse](https://openai.com/index/introducing-chatgpt-pulse/) uses conversations and feedback to select research. OpenAI describes the risk of revisiting completed projects. Waddleby makes the decision in the conversation and can reconsider when the owner supplies new information.
- [OpenClaw's automation model](https://docs.openclaw.ai/gateway/heartbeat) keeps scheduled work in editable jobs with instructions, settings and history. Waddleby exposes each planned job through the existing chat link and schedule controls.
- [Hermes persistent goals](https://hermesagent.com/docs/user-guide/features/goals) have stopping conditions and a turn budget. Its [scheduled jobs](https://hermesagent.com/docs/user-guide/features/cron) can suppress delivery when nothing changed. Waddleby limits each decision to one job and can record a silent outcome.

## How to decide

| Situation | Choice |
| --- | --- |
| “Keep a list of gardens. I'll compare them.” | Store the checklist and stop, even on Proactive. |
| Dates are needed for a meaningful fare comparison | Ask once in the topic and wait. A decline ends the request. |
| Known airports, dates and a clear need for travel options | Balanced can research flights. Proactive can include a related decision such as which arrival time fits hotel check-in. |
| A draft review would be useful before an upcoming meeting | Proactive can schedule one internal check at a specific time. |
| Owner explicitly schedules a reminder | Use the ordinary reminder tools independently of initiative. |

The database commits the question or job together with the topic and its link. Choosing no action leaves no runnable record. Checklists, inactivity and service restarts cannot regenerate a cancelled job. The worker observes the existing quiet hours and daily budget. Research can still be wrong, so results carry sources and no booking or purchase capability.

See [the client and server contract](../../deploy/chat.md#topic-research) for the tool fields and controls.
