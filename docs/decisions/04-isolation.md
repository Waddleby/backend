# 04 · Separate agent and browser execution

**Proposed.** v1 uses one dedicated unprivileged Linux agent container, read-only image, temporary workspace, no host socket, no host paths, no infrastructure credentials and only a controlled model egress route. Each attempt gets a fresh child and private home. Kill its process group and discard scratch on exit. One attempt at a time. Verify confinement in doctor, otherwise disable live inference.

Built-in tools and web search are disabled. Declining approval requests cannot prove no reads occurred. See [the runtime contract](../protocols.md) for the schema mismatch. On a shared or untrusted kernel require a sandboxed runtime such as gVisor or a dedicated VM after compatibility tests. Plain Compose shares the host kernel and targets a dedicated personal host.

Browser automation is off. A later browser must run in a separate disposable microVM with a fresh profile per attempt, a distinct web proxy and only broker commands. No model credentials. Disable input, capture and recording during takeover and reconcile on return. Hand off to the user's own app until those boundaries are tested.
