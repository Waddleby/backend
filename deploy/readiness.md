# Installation and operating checks

Use a dedicated directory and a unique Compose project per workspace. The default HTTP port binds to loopback. Use a private network and the [HTTPS setup](web.md#https-with-caddy) for another device. Run the commands below on the Docker host.

## Upgrading from a combined API and gateway

Use matching binaries and deployment files. The separate gateway requires a newer build than v0.1.0-beta.1. For Kubernetes follow the [chart upgrade guide](helm/waddleby/README.md). For Compose, keep the same project, private directory, volumes and app selection.

1. Let in-flight actions finish. Stop application writers using the old Compose files and verify a [paired backup](content.md#paired-backup). Preserve `web_access`, `web_mcp` and all account volumes.
2. Install the matching source or release files. Regenerate any downloaded Compose configuration. Run `python3 deploy/prepare.py` without `--apps` to retain selections, add `bus_gateway` and refresh the broker permissions. In custom overlays move connector variables, secrets and account mounts to `gateway`. Keep push, voice and device credentials on `chat`.
3. Run `docker compose config --quiet`, then `docker compose up -d --wait --force-recreate nats` and `docker compose up -d --wait` (add `--build` for source). Keep the old combined service stopped throughout.
4. Check `docker compose ps` and open Settings → Connectors. The API health check alone cannot tell you whether the gateway restored its journal. Verify any unconfirmed actions with the provider before retrying. Callback addresses and paired devices stay the same.

## First start

Use Git, Python 3 and Docker with Compose v2.24.4 or newer for source builds. A verified release bundle needs Python and Docker only after download. The installer uses your current Docker context. Check it with `docker context show` before starting.

```sh
python3 deploy/install.py
```

The installer validates the selected services and mounts, prepares credentials, builds or pulls images, prompts for Codex device sign-in and starts the stack. Never share the device code. The installer does not send a test prompt. Finishing onboarding and enabling integrations can use provider quota.

For a local test without provider sign-in use `python3 deploy/install.py --skip-login`. Set the owner password in the browser, then stop at the ChatGPT step. To continue later, run `docker compose exec agent codex login --device-auth` and retry the step. The separate plan provider has its own sign-in flow.

For manual connectors, prepare your [complete app list](web.md#deploy-connectors) first, including any credential files, and add `private/apps.json` to your Compose selection. If you downloaded the website generator ZIP, follow its `setup.sh` instructions instead. That script checks one live model reply.

## Diagnostics

Run `python3 deploy/install.py --check` after preparation to validate the Compose model without starting containers. Use `python3 deploy/install.py --status` to check running services and the completed migration. For the generated configuration, export `COMPOSE_FILE=compose.waddleby.yaml` first. Diagnostics do not perform external account reads. A healthy stack does not confirm provider login, connector permissions or external TLS.

| Symptom | What to do |
| --- | --- |
| Docker or Compose unavailable | Check `docker info`, `docker compose version` and the selected Linux context. |
| Existing database | Keep the project name and original secrets. Use the [upgrade and rollback procedure](releases.md#upgrade-and-rollback). Never use `down -v` to retry. |
| Setup interrupted before sign-in | Run the device login command above. Resume a prepared fresh install with `docker compose up -d --no-build --wait`. |
| Port occupied | Set a free `WADDLEBY_PORT` in the private `.env` for loopback access. Update local callback URLs as needed. |
| Connector settings return 503 | Check gateway, worker and NATS health. Verify the gateway credential and broker permissions came from the same preparation run. |
| Migration, worker or API unhealthy | Check `docker compose ps -a` and inspect logs for the failed service privately. Verify the database and content volume belong to the same backup. |
| Browser cannot connect | Request `/readyz` at your configured origin. Expect HTTP 204. Check the proxy and certificate if the container is healthy. |
| One-time password expired | Restart chat only on an unclaimed installation, then read `docker compose logs --since 2m chat` privately. A restart invalidates existing web sessions. |
| Connector missing | Check the app selection, file permissions and OAuth callback. Confirm the intended account and scheduled read permissions in Settings. |

## Usage and privacy

Review Activity after enabling an account. Start with only the reads you need. Restrict sending and other external changes to reviewed actions. Pause background processing before disconnecting a provider during maintenance.

- `WADDLEBY_SCHEDULED_AI=false` pauses scheduled inference. Simple reminders can still run.
- Neither has a daily quota. Pip decides what is worth a notification and Activity shows how much ran today. Settings up to v0.1.0-beta.5 used `WADDLEBY_DAILY_AI_RUNS`, `WADDLEBY_DAILY_UPDATES` and `WADDLEBY_DAILY_CONNECTOR_RUNS`. Delete those lines from `.env`. `prepare.py` stops if one was set to zero, so paused work cannot restart unnoticed.
- `WADDLEBY_CONNECTOR_CHECKS=false` pauses automatic connector wakes.
- Hosted screening has a separate `WADDLEBY_TRIAGE_MONTHLY_TOKENS` allowance, defaulting to 50000000. Exhaustion skips hosted scoring. Ordinary inference may continue. Local grouping is the default.
- Voice, direct chats, research, onboarding and background memory work can use other provider allowances. Use provider-side spending controls where available. No single Waddleby setting limits all spending.

Treat chat logs, traces, exported files and backups as private. A running worker clears incomplete upload parts and temporary triage context after 24 hours, webhook receipts after seven days and missed-update and pattern records after 30 days. After 31 days the worker removes discarded busy admissions with no recorded work in batches of up to 256. This keeps the full 30-day usage window. Failed, uncertain and completed calls remain available. The content collector expires meeting-history records after 90 days. These are separate from saved chat messages, documents and prior backups. Revoking access stops future use of that grant but does not remove previously saved content.

## Recovery and monitoring

Back up the [database and content together](content.md#paired-backup). Keep a separate encrypted copy of credentials, settings, broker state and provider registration. Verify restoration away from the active stack before any upgrade.

Check `docker compose stats --no-stream` and `docker compose ps -a` under normal load. Watch for rising memory, restarts, queue growth and failed migrations. Keep metrics listeners on the private metrics network. For Kubernetes use the [chart guide](helm/waddleby/README.md#usage-settings).

## Rehearse from source

In a clean backend checkout, `python3 deploy/install-test.py` exports the Git index into a temporary directory, boots an isolated project, exercises fictional Google configuration, enrolls a synthetic owner and verifies sign-in after restart. It deletes only its own test project. No model, OAuth or account calls are needed. Docker can download images and build dependencies.

Use `python3 deploy/install-test.py --soak-minutes 1440` for a 24-hour idle test outside CI. Each sample prints time, container name, CPU, memory usage and limit, and process count, then checks readiness ten times. This tests low-load health, not throughput or model quality. Run `sh deploy/smoke.sh` from a separate disposable checkout for the upgrade and paired restore checks.
