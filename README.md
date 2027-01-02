<p align="center">
  <img src="docs/images/pip.svg" alt="Pip waving" width="108">
</p>

<h1 align="center">Waddleby</h1>
<p align="center">A self-hosted personal assistant that follows up.</p>

<p align="center">
  <a href="https://github.com/Waddleby/backend/actions/workflows/test.yml"><img alt="Merge queue checks" src="https://github.com/Waddleby/backend/actions/workflows/test.yml/badge.svg?event=merge_group"></a>
  <a href="https://github.com/Waddleby/backend/actions/workflows/release.yml"><img alt="Release workflow" src="https://github.com/Waddleby/backend/actions/workflows/release.yml/badge.svg?event=workflow_dispatch"></a>
  <a href="LICENSE"><img alt="Apache License 2.0" src="https://img.shields.io/badge/license-Apache%202.0-164eac"></a>
</p>

<p align="center">
  <a href="https://waddleby.app/#tour">Interactive demo</a> ·
  <a href="https://waddleby.app/docs/">Quickstart</a> ·
  <a href="https://waddleby.app/configure/">Setup generator</a> ·
  <a href="CONTRIBUTING.md">Contribute</a> ·
  <a href="SECURITY.md">Security</a>
</p>

Ask Pip to plan a day trip, watch for the ferry operator’s reply and remind you before the reservation expires. When a message arrives, Pip can bring it back to the right conversation and draft a reply. You choose whether to send it.

<p align="center">
  <a href="docs/images/lucerne-mac.png"><img src="docs/images/lucerne-mac.png" width="69%" alt="The Lucerne trip topic on Mac, with an email waiting for approval in the chat and Friday’s plan open beside it"></a>
  <a href="docs/images/ferry-iphone.png"><img src="docs/images/ferry-iphone.png" width="24%" alt="For You on iPhone, asking whether to send an email that holds six ferry seats"></a>
</p>

*Fictional trip in the [apps for Mac, iPhone and iPad](https://github.com/Waddleby/app-apple). The web app runs next to the server.*

## Run your own server

For Linux AMD64 or ARM64, start with the [newest downloads](https://github.com/Waddleby/backend/releases) and [verify the signed checksums](deploy/releases.md#verify-the-downloads). The Compose bundle and Helm chart use the same prebuilt images. For a fresh Compose install, run `python3 deploy/install.py` in the extracted directory.

To build from source instead, use Git, Python 3 and Docker Compose v2.24.4 or newer. Run the following in a fresh directory on the Docker host.

```sh
git clone https://github.com/Waddleby/backend.git
cd backend
python3 deploy/install.py
```

The installer checks the Compose settings, prepares local credentials and builds or pulls the services. It stops if a database volume already exists. Connect your ChatGPT plan in the browser after the first sign-in. See [plan setup](deploy/plan.md) and [diagnostics and recovery](deploy/readiness.md).

Open [127.0.0.1:8080](http://127.0.0.1:8080). Read `docker compose logs chat` privately. Use the temporary password and replace it within 30 minutes. You can start without connecting any apps.

- **Remote access** — follow the [HTTPS installation guide](deploy/web.md#first-install) before pairing devices. Keep the server on a trusted network.
- **Apps, keys and models** — set them up in the web app under **Settings → Server**. See [connectors](deploy/web.md#connectors) and, for an installation from before, [settings that moved](deploy/README.md#settings-that-moved-to-the-web-app).
- **Kubernetes** — review the [Helm chart](deploy/helm/waddleby/README.md), network policies and storage requirements.
- **Existing installations** — follow [upgrade and rollback](deploy/releases.md#upgrade-and-rollback) before changing the running version.
- **Offline evaluation** — [try the supplier week](#try-the-supplier-week) in a separate checkout without signing in or contacting a model provider.

## Before connecting accounts

- **Inference** uses your configured provider. Selected conversation and connector context can leave the server. See [model routing](deploy/agents.md) and [ChatGPT plan authorization](deploy/plan.md).
- **Connectors** have per-account permissions. Review [Google Workspace](deploy/web.md#google-oauth), [Slack](deploy/slack.md), [T3 Code](deploy/t3code.md) and [Discord account risks](connector/discord/README.md) before enabling them.
- **Recovery** requires PostgreSQL and the matching content archive. [Back up both](deploy/content.md) and protect configuration, credentials and pairing data separately. See [upgrades](deploy/README.md) and [private metrics](deploy/metrics.md).
- **Client developers** can use the [v1 API contract](contracts/client/v1/README.md) and its HTTP and WebSocket fixtures.

## Try the supplier week

From the project root with Python 3 and Docker Compose installed, run

```sh
python3 deploy/prepare.py
docker compose -f compose.yaml -f deploy/compose/replay.yaml run --rm --build broker replay
docker compose -f compose.yaml -f deploy/compose/replay.yaml run --rm broker doctor
docker compose -f compose.yaml -f deploy/compose/replay.yaml run --rm broker activity
```

The broker runs once and exits. Run `docker compose -f compose.yaml -f deploy/compose/replay.yaml run --rm broker replay` again to read the same committed week. Use `docker compose down` to stop the database and retain its volume. Keep the matching owner-only `private/` directory. See [database operations](deploy/README.md).

The simulated week starts on 7 December 2026 UTC. Each morning produces a brief. On Wednesday the sync is incomplete, so the brief warns that the status is unverified. The afternoon poll records the recovery quietly. Six other afternoon polls stay silent. Only three material changes are assessed. The supplier fixture runs independently of Main Chat and never calls a live model.

## Backend layout

![Clients connect to the API. NATS links the API, worker, MCP gateway and agent. The API and worker share PostgreSQL and the content volume.](docs/images/architecture.svg)

The API authenticates your device and saves your message in PostgreSQL. The worker picks up the request and uses NATS to send selected context to the agent and tool requests to the MCP gateway. Results and live updates travel back over NATS.

The agent calls the model provider. The gateway holds connector credentials, checks permissions and requires your approval before making changes in connected apps. Only the API and worker have direct access to PostgreSQL and your private files. [Trace a request from chat to an approved action](https://waddleby.app/docs/architecture/).

The `waddleby` binary routes commands through Cobra. Each role decodes its own Viper configuration. Command flags take precedence over `WADDLEBY_*` environment variables, followed by the optional `--config` file and defaults. Run `waddleby worker --help` for the current worker settings.

| Package | Responsibility |
| --- | --- |
| `cmd` | Role configuration, local credential files, readiness and shutdown |
| `api` | WebSocket operations, HTTP fallback and live preview snapshots |
| `chat` | Conversation state, access checks, projects, schedules and atomic commits |
| `content` | [Owner files](deploy/content.md), integrity checks and cleanup |
| `worker` | Admission across independent conversations and capacity reserved for owner input |
| `turn` and `bus` | Shared turn messages and their NATS transport |
| `inference`, `agenttools` and `mcpclient` | Prompts, tool validation and permitted MCP reads |
| `evals` | Synthetic cases, replay, live comparison and grading without an executor |
| `setup` | Forms of the settings page for apps, keys, models and background work |
| `triage` | [Routine batching and optional scoring by OpenAI Decisions or a model you choose](deploy/connectors.md#how-an-event-wakes-pip). Critical events wake the agent directly. |
| `console` and `push` | Sign-in, device pairing and Apple notifications |
| `browser` | [Optional shared browser](deploy/browser.md): the proxy and relay around Chrome, the Node service that operates it and the client of the worker |
| `gateway` and `connector` | Account permissions, approval checks, provider sessions, tools and events |
| `telemetry` | Bounded operational metrics and structured logs |
| `migrations` | Embedded schema, manifest verification and database provisioning |
| `week` and `broker` | Isolated supplier replay |

Core NATS carries immediate change notifications, previews, requests and corrections. A one-second recovery scan picks up queued SQL work after a missed notification. JetStream acknowledges agent results. The [upgrade guide](deploy/README.md) covers the change from schema 013.

Each conversation has one foreground turn. Independent research can run alongside it. A follow-up normally steers that turn. The worker checks the exact input sequence against PostgreSQL before committing the reply and tool actions. An answer or decline, a queued task, or a change to saved memory keeps later questions separate. Each forwarded note enters the destination turn once, either in the initial context or as a live update. Only a confirmed admission refusal is safe to retry automatically after a transport failure. Checks of incoming events are the exception. They only read, and their result counts only under a valid lease, so one with an unknown outcome runs again up to twice. Scheduled retries keep the same occurrence, budget reservation and research scope. Before retrying a Main Chat follow-up, the worker rebuilds its history at the original message sequence so forgotten notes stay out of the retry.

## Skills and evaluation

Read [how to add a procedure](deploy/agents.md#skills) and [how to compare model behavior](evals/README.md). Run `go run ./cmd/waddleby eval` to replay the synthetic suite locally. The evaluator does not open your database or dispatch proposals. The separate `--live` option uses provider quota.

## Development

Go 1.27.5 builds the service binaries. Keep the two supplier fixture binaries together. The assistant starts the sibling fixture peer with an empty environment.

```sh
go build -o .cache/bin/ ./cmd/waddleby ./cmd/assistant
.cache/bin/assistant demo
go test -race ./...
go vet ./...
golangci-lint run ./...
./deploy/chat-test.sh
sh deploy/eval.sh week
./deploy/smoke.sh
```

`./deploy/check.sh` runs all the checks of the merge queue at once, except Helm and Kotlin.

The optional `--pprof-addr 127.0.0.1:6060` flag starts a separate loopback profiling listener within the service's network namespace. It defaults to off.

Docker builds accept `VERSION`, `COMMIT` and `BUILD_DATE` as build arguments. Supply the same values for all roles. Use `waddleby --version` to inspect the running artifact. The release workflow compares both binaries from two independent builds with identical stamps. See [CI and releases](docs/ci.md) for required checks and the release process.

The chat test copies a migrated database for every `Test…Database` scenario and runs four groups at a time. Set `WADDLEBY_TEST_LANES` to change that. A new scenario needs only the name. The recovery test restores a dump into a second cluster, switches databases, reapplies grants and checks real logins. Both use disposable projects and remove their own volumes. After an intentional trace change, inspect the CLI diff before regenerating the sample with `.cache/bin/assistant demo > contracts/supplier-week.json`.

The optional [contract checks](contracts/README.md) use Node 26 and pnpm 12.29.0. Run `pnpm install --frozen-lockfile` and `pnpm test:contracts`. Node and TypeScript are development tools only.

[Architecture and decisions](docs/architecture.md) · [Trust boundaries](docs/threat-model.md) · [Repository layout](docs/decisions/02-repository.md)

## License

Original backend code is licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for third-party materials and attribution.

The license does not cover our artwork: Pip, the app icons, the logo, and our own pictures and screenshots, here everything in [docs/images](docs/images) and Pip in `console/pip.svg`. All rights to it are reserved. You may use it unchanged to build, run, contribute to and pass on Waddleby itself, including its container images. You may not use it for another product, or to make a changed version look like the official Waddleby.
