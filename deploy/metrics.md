# Backend logs and metrics

API, gateway, worker, agent and optional triage services log JSON to stderr. The CLI keeps its normal output, including the one-time enrollment password on stdout. Treat container logs as private. Operational warnings classify failures without printing raw driver errors, tool payloads, URLs or account identifiers. Repeated service warnings are limited by operation and reason. Counters still record every failure.

## Enable scraping

Each process has its own Prometheus registry. The metrics listener is disabled by default. Only `GET /metrics` is available on that listener. Scraping reads in-process counters, Go runtime data and local client statistics. It makes no database, broker or provider requests.

Add [deploy/compose/metrics.yaml](compose/metrics.yaml) to the existing Compose file list. Keep the same project name, volumes and all other overlays. If using [hosted](compose/triage.yaml) or [local](compose/model.yaml) screening, also include [deploy/compose/metrics-triage.yaml](compose/metrics-triage.yaml). Keep Caddy last. Recreate the affected services using that file list.

The overlay needs Docker Compose with `interface_name` support. It binds each listener only to the dedicated internal `metrics0` interface. No scrape ports are published to the host. This also works for the worker, which must stay on internal networks. Give only trusted scrapers access to the monitoring network. The endpoint has no authentication, and a network peer can reach any other listeners bound to all interfaces.

For example, if the Compose project is named `assistant`, attach your existing Prometheus, VictoriaMetrics or vmagent container to `assistant_metrics` as an external network. Keep its normal network as well. Configure these jobs in Prometheus or the file selected by VictoriaMetrics' `-promscrape.config`. Remove the triage job when that service is absent.

```yaml
global:
  scrape_interval: 30s
scrape_configs:
  - job_name: waddleby-chat
    static_configs:
      - targets: ['chat:9091']
  - job_name: waddleby-gateway
    static_configs:
      - targets: ['gateway:9095']
  - job_name: waddleby-worker
    static_configs:
      - targets: ['worker:9092']
  - job_name: waddleby-agent
    static_configs:
      - targets: ['agent:9093']
  - job_name: waddleby-triage
    static_configs:
      - targets: ['triage:9094']
```

For standalone processes use `--metrics-addr 127.0.0.1:9091` or `WADDLEBY_METRICS_ADDR` with a distinct loopback port per role. Private IPs also work on trusted networks. Public IPs and wildcard binds are rejected.

Check targets with `up{job=~"waddleby-.*"}`. A value of 1 means the scraper reached that process. Check `waddleby_nats_connected` and the service readiness probes separately.

## Interpret the signals

- `waddleby_operations_total{operation,outcome}` records service operations. HTTP labels identify route families. Rejected handshakes count under `http_socket`. Upgraded connections count under `socket` on close, separately from HTTP latency and socket request outcomes. A retried send can make several requests but only one `chat_send` insertion. The worker's interactive, background and incident counts describe finished processing, including failed work. Check `turn` and `settlement` for execution and commit outcomes. The `event` counter records one result per batch. A failed item takes precedence over a retry, then a deferred investigation.
- `waddleby_operations_in_flight` and `waddleby_operation_duration_seconds` cover timed stages. For API and worker writes, `clock_wait` measures the PostgreSQL sync clock lock query after the transaction starts. `clock_hold` measures from acquisition through commit or rollback. Its `closed` count includes rejected commands. The histogram `waddleby_sync_clock_duration_seconds` breaks the same timings down by `phase` and a fixed `writer`. Compare `attachment` with `send` for messages with and without uploads. The `background` label groups work using the shared connector transaction. Socket time is the authenticated session lifetime. Independent stages overlap, so do not add their times.
- `poll` counts per-route checkpoints and delays. `deferred` means another page is due and `rate_limit` means the provider asked to wait. `poll_cycle` reports failures before route checks start. `triage_rpc` tracks decision calls even when the worker falls back to normal processing.
- `result_lookup` records failed JetStream reads during live turns and recovery. `recovery_lookup` counts errors during recovery only. A missing result is normal while a job is running. `recovery/recovered` counts a committed recovery of a stored result. Check `event` or `settlement` for the outcome of applying it, which can still fail or be discarded.
- `waddleby_slots{lane}` shows configured capacity, reserved headroom and active worker reservations. Reserved capacity is part of the total.
- `waddleby_model_tokens_total{kind,role}` counts provider-reported usage at the agent. Cached tokens are included in input. Do not sum all kinds. Missing reports are excluded. `waddleby_model_first_event_seconds` and `waddleby_model_retries_total` measure provider behavior.
- `waddleby_model_unavailable{problem}` is 1 while background work waits for the model provider. `problem` is `limit`, `sign_in`, `refused`, `model`, `outage`, `rate` or `agent`. `waddleby_updates_waiting` counts the updates that wait. The worker refreshes both every 15 seconds. `event/abandoned` counts updates given up because of their age or number.
- `waddleby_model_steps{waited}` is the number of model requests of each completed turn. `waited="true"` means that a person waited for the answer.
- `waddleby_connected_tools_total{service,found}` counts calls of connected tools in chats, topics and calls. `offered` and `recent` tools were [in the prompt](agents.md#likely-tools), `searched` ones took extra steps.
- `waddleby_db_connections{state}` and `waddleby_db_wait_seconds_total` show pool pressure. `waddleby_nats_reconnects_total` counts reconnects since process startup. Go and process collectors provide memory, goroutine and restart signals.

The worker initializes failure counters at zero. A rate needs a sample before the failure, so also check logs for errors during startup. For the busiest worker operations by failure rate per second, use

```promql
sum by (operation, outcome) (rate(waddleby_operations_total{job="waddleby-worker",outcome=~"error|failed|timeout|commit_failed"}[5m]))
```

## Alert rules

The chart exposes metrics and creates no rules. Add these to your own `PrometheusRule` or rule file.

```yaml
- alert: WaddlebyCannotThink
  expr: max by (problem) (waddleby_model_unavailable{job="waddleby-worker"}) == 1
  for: 15m
  annotations:
    description: Background work waits because of {{ $labels.problem }}. See deploy/plan.md.
- alert: WaddlebyUpdatesDropped
  expr: increase(waddleby_operations_total{job="waddleby-worker",operation="event",outcome="abandoned"}[1h]) > 0
```

## Prompt cache

Every request after the first of a turn repeats earlier input, so a high total share can hide that nothing survives between turns. `first_input` and `first_cached` count only the first request of each turn.

```promql
sum by (role) (increase(waddleby_model_tokens_total{kind="first_cached"}[1d]))
  / sum by (role) (increase(waddleby_model_tokens_total{kind="first_input"}[1d]))
```

[cache.sql](cache.sql) explains a low share from the stored attempts. It is read-only and prints counts and sizes, never content.

```sh
docker compose exec -T postgres psql -X -U postgres -d assistant < deploy/cache.sql
```

- Many `prefixes` for one role mean the tools or instructions change between turns.
- Few prefixes and short gaps with no hits point to routing. Compare with [`eval cache`](plan.md#prompt-cache).
- Hits that stop after a certain gap show how long entries last.

## Jobs within a role

Several jobs share a role, such as the lead, writer and checker of a research team. [work.sql](work.sql) compares them over the last 7 days: turns, failures, model, effort, time and tokens. It is read-only and prints counts and sizes, never content. Attempts from before this was recorded have no job name.

```sh
docker compose exec -T postgres psql -X -U postgres -d assistant < deploy/work.sql
```

## Gateway

The gateway counts tool requests in `waddleby_gateway_requests_total{operation,outcome}`. A pending request still needs approval. The worker's `rpc` success means a reply arrived, which can include a pending approval. Keep the jobs separate.

`waddleby_gateway_provider_attempts_total{service,outcome}` counts provider dispatches and discovery. One operation can make multiple HTTP calls. Check `waddleby_gateway_in_flight` and `waddleby_gateway_transport_errors_total{reason}` for saturation or lost replies.

For the 95th percentile of API call time in seconds, use

```promql
histogram_quantile(0.95, sum by (le) (
  rate(waddleby_gateway_duration_seconds_bucket{job="waddleby-gateway",operation="call"}[5m])
))
```

Check `waddleby_gateway_review_outcomes_total{state=~"unconfirmed|recovered"}` and the uncertainty warnings before retrying any external action. A recovered action may have run before a restart. Startup recovery can precede the first scrape, so an increase over a time window can miss it. All counters reset on restart.
