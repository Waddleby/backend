# Use this owner's ChatGPT plan

Every model call uses the owner’s ChatGPT plan through the Responses API. Each process uses one owner’s installation. Never mount someone else’s registration or one from another machine.

## Connect

Sign in to Waddleby in the browser and choose **Connect ChatGPT**. The callback only works on a loopback address, never through the [Caddy HTTPS proxy](web.md#https-with-caddy). If the server is another machine, forward its port first and open [127.0.0.1:8080](http://127.0.0.1:8080) on your computer.

```sh
ssh -L 8080:127.0.0.1:8080 your-server
```

The agent keeps the registration in the `plan_home` volume. This is separate from Slack and Google OAuth.

To keep it in a host directory, or to run evaluations from a checkout, use the CLI on a machine with a browser. Use a private directory with mode 0700 outside the checkout that the agent container can read and write (UID 10001 on Linux).

```sh
export WADDLEBY_PLAN_DIR="$HOME/.config/waddleby/plan"
go run ./cmd/waddleby plan login --plan-dir "$WADDLEBY_PLAN_DIR"
go run ./cmd/waddleby plan check --plan-dir "$WADDLEBY_PLAN_DIR"
```

The check lists every model your [role settings](agents.md#configuration) use, the roles that need it and whether the plan has it. It fails if a required model is missing. Only GPT-6.1 Terra for quick web questions is optional, because another model takes over. The check reads the plan’s model list and runs no model. Give it the same `WADDLEBY_MODELS_*` settings as the agent, or run it where they are already set:

```sh
docker compose exec agent waddleby plan check
```

Use the system browser to approve plan usage. Waddleby exchanges a PKCE code on loopback and validates the ID token, state, nonce, identity and scope. The registration and rotating grant are stored in an owner-only directory and file, without application-level encryption. Keep that folder on an encrypted disk and out of source control and shared backups. Restrict access to the owner and the local agent. A pre-existing Waddleby registration can be reused on the same installation. Stop the agent before switching registrations or signing out. Use `plan logout --plan-dir "$WADDLEBY_PLAN_DIR"` to clear the grant and request revocation.

For a host directory append `deploy/compose/plan.yaml` to the Compose file list and set its absolute path in `WADDLEBY_PLAN_DIR`. Background work used to be off with this overlay, so in this release it also needs `WADDLEBY_PLAN_BACKGROUND=true` as your agreement.

The plan also covers scheduled work, connected events, private workers, research and memory upkeep. `WADDLEBY_SCHEDULED_AI` and `WADDLEBY_CONNECTOR_CHECKS` turn off scheduled work and event checks separately. Pausing in the app stops all background work. No failing plan request is switched to a billed API key.

The agent reuses WebSockets between independent turns. Response IDs are scoped to one turn. HTTP streaming is used when an initial upgrade fails. The adapter discards failed partial turns and never repeats an uncertain send automatically. Only the tool catalog authorized by the current server snapshot is available. Only calls, the research they start and all quick web lookups ask the plan for `priority`, because it may use the allowance up faster. The plan reports its default tier either way. In a side-by-side check in December 2026, five spoken requests took 4.7 to 5.6 seconds with it and five took 6.8 to 11.4 seconds without. It refuses `fast`. Model usage is measured from provider events. Published API estimates do not measure subscription consumption.

## Prompt cache

The plan reuses input that starts exactly like an earlier request. It finds that input through the `Session-Id` header, which the agent derives from the registration and the role. `prompt_cache_key` has no effect here, and explicit cache breakpoints are rejected. These rules were measured in December 2026 and are not documented by the provider.

- Reuse ends at the end of a message. Past exchanges are separate messages, and the workspace snapshot with the current time comes last.
- Partial reuse starts at about 2,000 shared tokens. Shorter private jobs do not benefit.
- GPT-6.3 Astra still found its entries after nine minutes in three of three trials. After twenty minutes the first request missed in all three.
- GPT-6.2 Sol, which Wren uses, reused input between turns seconds apart. With five minutes in between it reused none, in 5 test turns and 15 turns of a running installation.

Measure a change before keeping it. The command spends quota on invented events and chats and opens a new connection for every turn, as turns minutes apart do.

```sh
go run ./cmd/waddleby eval cache --live --plan-dir "$WADDLEBY_PLAN_DIR"
```

See [cache metrics](metrics.md#prompt-cache) for a running installation.

## Optional services

Use `deploy/compose/triage.yaml` for Decisions or [another screening provider](connectors.md#another-provider-or-your-own-server) and `voice` in the [app selection](web.md#deploy-connectors) for GPT-Live. Set `WADDLEBY_DECISIONS_API_KEY` and `WADDLEBY_LIVE_VOICE_API_KEY` in the private Compose environment. Prefer separate restricted project keys. The agent receives neither key. Project charges are separate from plan sign-in.

Decisions defaults to shadow scoring. Set `WADDLEBY_TRIAGE_MODE=filter` to apply high-confidence routine results. Single events and batches with a protected one bypass that classifier. Explicit rules, active commitments, linked resources and recently missed events retain agent review. The worker checks those conditions again before suppressing noise. Failure to classify leaves the event eligible for review. The server queues discretionary notices during a pending conversation or visible question and rechecks them on the next eligible brief pass. Important work and critical alerts keep their existing rules. No client update is needed for the v1 contract.

## Check

Run `go run ./cmd/waddleby eval` offline. With consent, `go run ./cmd/waddleby eval --plan-dir "$WADDLEBY_PLAN_DIR" --live --json` uses plan quota for synthetic turns. For the week fixture export the same directory and run `sh deploy/eval-week.sh --live`. The week uses a disposable database, simulated exchange and isolated message bus. Never supply real account data in fixtures.
