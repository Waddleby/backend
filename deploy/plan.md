# Use this owner's ChatGPT plan

Waddleby has two inference providers. Choose `codex` for the existing app-server or `plan` for the direct Responses adapter. Each process uses one owner's installation. Keep the plan directory outside the checkout. Never mount someone else's registration, a Codex home as a plan directory, or a registration from another machine. The directions below assume Docker and a browser on the same host.

## Connect

Use the CLI from the backend checkout to connect the plan provider. The plan’s browser callback is local to that machine. It cannot run through the [Caddy HTTPS proxy](web.md#https-with-caddy). This is separate from Slack and Google OAuth. Use a private plan directory with mode 0700 that the agent container can read and write (UID 10001 on Linux). Keep it outside the checkout.

```sh
export WADDLEBY_PLAN_DIR="$HOME/.config/waddleby/plan"
go run ./cmd/waddleby plan login --plan-dir "$WADDLEBY_PLAN_DIR"
go run ./cmd/waddleby plan check --plan-dir "$WADDLEBY_PLAN_DIR"
```

Use the system browser to approve plan usage. Waddleby exchanges a PKCE code on loopback and validates the ID token, state, nonce, identity and scope. The host registration and rotating grant are stored in an owner-only directory and file, without application-level encryption. Keep that folder on an encrypted disk and out of source control and shared backups. Restrict access to the owner and the local agent. A pre-existing Waddleby registration can be reused on the same installation. Stop the agent before switching registrations or signing out. Use `plan logout --plan-dir "$WADDLEBY_PLAN_DIR"` to clear the grant and request revocation.

Append `deploy/compose/plan.yaml` to the deployment's Compose file list and configure the absolute host path in `WADDLEBY_PLAN_DIR`. Set `WADDLEBY_PLAN_BACKGROUND=true` only when the owner expressly authorizes background plan use, including scheduled work, connected events, private workers and research. Without this permission the plan adapter serves interactive conversations and the existing Codex setup is still required for background work. To return to Codex remove that overlay and restart the agent and worker. No failing plan request is automatically switched to a billed API key.

The agent reuses WebSockets between independent turns. Response IDs are scoped to one turn. HTTP streaming is used when an initial upgrade fails. The adapter discards failed partial turns and never repeats an uncertain send automatically. Only the tool catalog authorized by the current server snapshot is available. The provider may return the default tier regardless of configured Codex speed. Model usage is measured from provider events. Published API estimates do not measure subscription consumption.

## Prompt cache

The plan reuses input that starts exactly like an earlier request. It finds that input through the `Session-Id` header, which the agent derives from the registration and the role. `prompt_cache_key` has no effect here, and explicit cache breakpoints are rejected. These rules were measured in December 2026 and are not documented by the provider.

- Reuse ends at the end of a message. Past exchanges are separate messages, and the workspace snapshot with the current time comes last.
- Partial reuse starts at about 2,000 shared tokens. Shorter private jobs do not benefit.
- Entries were still there after nine minutes in three of three trials. After twenty minutes the first request missed in all three.

Measure a change before keeping it. The command spends quota on invented events and chats and opens a new connection for every turn, as turns minutes apart do.

```sh
go run ./cmd/waddleby eval cache --live --plan-dir "$WADDLEBY_PLAN_DIR"
```

See [cache metrics](metrics.md#prompt-cache) for a running installation.

## Optional services

Use `deploy/compose/triage.yaml` for Decisions and `voice` in the [app selection](web.md#deploy-connectors) for GPT-Live. Set `WADDLEBY_DECISIONS_API_KEY` and `WADDLEBY_LIVE_VOICE_API_KEY` in the private Compose environment. Prefer separate restricted project keys. The agent receives neither key. Project charges are separate from plan sign-in.

Decisions defaults to shadow scoring. Set `WADDLEBY_TRIAGE_MODE=filter` to apply high-confidence routine results. With adaptive routing enabled, singleton and protected batches bypass that classifier. Explicit rules, active commitments, linked resources and recently missed events retain agent review. The worker checks those conditions again before suppressing noise. Failure to classify leaves the event eligible for review. The server queues discretionary notices during a pending conversation or visible question and rechecks them on the next eligible brief pass. Important work and critical alerts keep their existing rules. No client update is needed for the v1 contract.

## Check

Run `go run ./cmd/waddleby eval` offline. With consent, `go run ./cmd/waddleby eval --provider plan --plan-dir "$WADDLEBY_PLAN_DIR" --live --json` uses plan quota for synthetic turns. For the week fixture set `WADDLEBY_PROVIDER=plan`, export the same directory and run `sh deploy/eval-week.sh --live`. The week uses a disposable database, simulated exchange and isolated message bus. Never supply real account data in fixtures.
