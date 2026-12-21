# 15 · Let the assistant organize topics within existing authority

**Decided for v1.** Chat is the permanent conversation entry, with a generated internal topic ID. The assistant may create a topic, maintain its short status and mark it done without prompting. These are reversible attention decisions. Enforce [topic permissions](../../deploy/chat.md#topics-tasks-and-agent-tools) in the backend. Every effective agent change produces one audited, undoable, quiet system line in Chat. Preserve privacy in that line.

A topic is a view and a retrieval boundary. Creating one cannot subscribe to a source, change a grant, expose a private transcript or create an external operation. The owner controls pinning, renaming, archival, explicit moves, merges and reopening. New work can be assigned automatically at creation. Existing history moves only after an explicit review. Keep canonical IDs and stable links through merges. This avoids silently changing the context of a pending approval.
