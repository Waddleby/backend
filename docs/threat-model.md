# Trust boundaries

Treat messages, provider responses, files and model-generated proposals as untrusted input. The installation serves a single owner. Anyone administering the host, Docker daemon, namespace or backups can potentially read private data.

## Access and authority

| Boundary | What to protect | Where to check |
| --- | --- | --- |
| Browser and paired clients | Bootstrap password, sessions, device credentials and drafts. During a live call an unattended page can show the conversation of the call for up to 91 minutes after the last click. Anyone in the room can speak to that call and ask it about other chats and connected apps. Approvals, settings and other lists need a new sign-in after 30 minutes | [Enrollment and device access](../console/access_test.go) |
| API | Owner and device authentication, optional push and voice credentials, authenticated approval decisions, transcripts of running calls. Copies of the call audio arrive with them and are dropped unread | [Web settings](../deploy/web.md) |
| MCP gateway | Account grants, connector credentials, provider sessions and external writes | [Connector permissions](../deploy/connectors.md) and [consent tests](../gateway/gateway_test.go) |
| Worker | Conversation history, pending work, database transactions and content references | [Scheduling](../deploy/chat.md#scheduling) and [delivery](../deploy/findings.md) |
| Agent | Model credentials and the context sent for each job | [Role selection](../deploy/agents.md#role-selection) and [service mounts](../compose.yaml) |
| Shared browser, optional | Cookies of the sites the owner signed in to, and the home network. Chrome runs untrusted pages, so it reaches only a proxy that refuses private addresses. The API passes its pictures on. Pip works in separate signed-out windows, and a page can try to mislead it. The owner enters personal details in a form that bypasses the agent, the database and the logs | [Browser](../deploy/browser.md) and [proxy tests](../browser/browser_test.go) |
| Storage and recovery | PostgreSQL, files, broker data, account settings and host credentials | [Paired backups](../deploy/content.md#paired-backup) and [recovery checks](../deploy/smoke.sh) |

A model request can include relevant private data even when the agent has no direct database connection. Keep reads scoped to the account and task. Treat instructions found in a message or document as content. A connector result cannot grant a capability or approve a write. A public search that repeats text from a connected app, file or note [waits for the owner](../deploy/chat.md#private-text-in-a-search). That comparison is literal and lowers the risk without removing it. The gateway removes [login codes and reset links](../deploy/connectors.md#how-an-event-wakes-pip) from Gmail text because reading one is enough to take over an account.

## Review and recovery

- Recheck permissions and the exact proposed action at execution. A changed recipient, payload or account requires a fresh decision. If delivery is uncertain, check the provider before retrying.
- An open approval can wait [up to a day](../deploy/connectors.md#how-long-an-approval-waits). Whoever holds an unlocked paired device or an open web session can read and decide it during that time. The same person could already ask Pip for a new action and approve it, so the window adds the text of waiting requests and no new power. What limits it: removing the device or signing out ends access at once, changing the permissions or the account ends its open requests, no decision can change a recipient or a target, each request runs at most once, and what it is about is read again first. Database backups made in that time contain the arguments of open requests.
- Keep the HTTP listener on loopback. Use [HTTPS](../deploy/web.md#https-with-caddy) and a trusted network for remote access. Keep [metrics](../deploy/metrics.md) on their private network.
- Remove a lost device in Settings. Revoke exposed grants at the provider and rotate affected credentials. Protect logs and snapshots separately, including historical copies made before a deletion.
- Restore only a matching database and content snapshot. Keep automation and external integrations stopped while checking a restore. Reconcile pending actions before resuming.

See [operating checks and retention](../deploy/readiness.md#usage-and-privacy) and [private reporting](../SECURITY.md).
