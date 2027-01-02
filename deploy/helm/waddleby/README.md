# Waddleby on Kubernetes

This chart runs one owner's backend in a dedicated namespace. It installs single instances of the API, gateway, worker, agent, PostgreSQL 19 and NATS JetStream, a migration Job and optional hosted triage. It creates no public endpoint or cloud resources. It is a single-instance deployment with downtime during upgrades.

## Before installation

- Use Helm 3, Kubernetes 1.30 or newer, and an IPv4 cluster with a CNI enforcing both directions of [NetworkPolicy](https://kubernetes.io/docs/concepts/services-networking/network-policies/). Use dedicated, trusted nodes or encrypted pod networking. The PostgreSQL and NATS connections inside this deployment use authentication without TLS. Policies alone do not encrypt traffic.
- Use encrypted persistent storage with POSIX permissions, atomic rename, file locking, fsync and fsGroup support. Content is shared by the API, worker and migration Job and defaults to ReadWriteMany. Select a compatible class in `storage.content.className`. ReadWriteOnce for content works only if all three workloads can mount on the same node. Use a single-node cluster for that setting. The other four claims default to ReadWriteOnce.
- Restrict namespace administration, pod creation and labeling, port forwarding, exec, log access and Secret reads to trusted operators. Enable [Secret encryption at rest](https://kubernetes.io/docs/concepts/security/secrets-good-practices/). The API logs a temporary enrollment password on a fresh installation. Keep bootstrap logs out of shared collectors.
- For a [packaged release](../../releases.md), use the bundled image digests and skip the two Docker builds. For a source installation, build both Linux targets from the same source revision. Preload the local tags on every eligible node for testing. For a registry, push both images privately, set `images.chat` and `images.agent` to immutable digest references and change `images.pullPolicy` to `IfNotPresent`. Configure `images.pullSecrets` as a list of objects with a `name` key if needed.

Check your kubectl context. Run from the backend checkout or the extracted release directory.

```sh
docker build --target chat -t waddleby-chat:local .
docker build --target agent -t waddleby-agent:local .
kubectl create namespace waddleby
kubectl label namespace waddleby pod-security.kubernetes.io/enforce=restricted
```

## Fresh credentials and installation

Create a fresh credential set once. Use a protected staging directory outside the checkout. The existing generator produces independent service passwords and the NATS permissions that match them. Store an encrypted copy of the generated directory in your secret manager, then remove the staging copy. Never import an entire installation's private directory into a Secret.

```sh
set -eu
umask 077
work=$(mktemp -d)
mkdir "$work/deploy"
cp deploy/prepare.py "$work/deploy/"
python3 "$work/deploy/prepare.py"
kubectl -n waddleby create secret generic waddleby-credentials --from-file="$work/private"
```

Review [values.yaml](values.yaml). Save overrides outside the chart, for example in `my-values.yaml`. Use `{}` if all defaults fit. Keep credential values out of Helm history. Only the existing Secret name and individual key references appear in the manifests.

```sh
# For a packaged release set chart to the verified .tgz archive instead.
chart=deploy/helm/waddleby
helm lint --strict "$chart" -f my-values.yaml
helm install pip "$chart" -n waddleby -f my-values.yaml --wait --wait-for-jobs --timeout 20m
kubectl -n waddleby get pods,jobs,pvc,networkpolicies
kubectl -n waddleby logs deployment/wb-pip-api
kubectl -n waddleby port-forward --address 127.0.0.1 service/wb-pip-entry 8080:8080
```

Open http://127.0.0.1:8080 and replace the temporary password. Use the same loopback address for ChatGPT plan login. The plan covers chats and background work, such as scheduled work, connected events and research. [Usage settings](#usage-settings) turn parts of it off. If an earlier chart had background work off, the upgrade stops until you set `planBackground: true` to agree. Delete the value afterwards. The agent keeps credentials on its own claim. `provider` is deprecated and only accepts `plan`.

The migration Job uses the backend's advisory lock, validates file references and provisions missing database roles. It retries while PostgreSQL starts. The API and worker can restart during initial provisioning and only report ready after database and broker checks. Inspect the Job and pod events if installation times out. Do not regenerate credentials for an existing database.

## Network boundaries

Every release starts with ingress and egress denied. Matching policies grant only these paths.

| Source | Destinations |
| --- | --- |
| API | PostgreSQL, NATS and DNS. Optional public HTTPS |
| Web app | Nothing |
| Entry | API, web app and DNS |
| Gateway | NATS and DNS. Optional public HTTPS for connectors and one private Home Assistant address |
| Worker | PostgreSQL, NATS and DNS |
| Migrator | PostgreSQL and DNS |
| Agent | NATS, DNS and optional public HTTPS, enabled by default |
| Triage | NATS, DNS and public HTTPS, or only one private address with `network.triage.cidr` |
| PostgreSQL and NATS | No initiated connections |

The DNS rule selects CoreDNS by namespace and pod labels. For node-local caching set `network.dnsCIDR` to the resolver's IPv4 /32. Public HTTPS excludes private, loopback, link-local, shared carrier and other special ranges. Add publicly routed cluster and organization ranges to `network.excludeCIDRs`. Standard policies cannot restrict HTTPS by hostname. For tighter controls, enforce domain restrictions in your CNI or egress gateway. Check how your CNI handles translated addresses and node traffic. Other policies granting access are additive.

Use an existing **private** TLS proxy for LAN or VPN access. Forward the original host and WebSocket upgrades to `wb-pip-entry:8080` in the release namespace. With the Gateway API set `web.parentRefs` together with `web.proxyNamespace` and `web.proxyLabels`, which name the pods of the gateway for the network policies, and the chart adds a route that sends the paths of the backend to `wb-pip-api` and the rest to `wb-pip-entry`, which passes them to the web app or explains that it is down. Block public sources and the loopback-only `/auth/` callback at the proxy. The route leaves that callback out. Cilium’s own gateway has no pods to name. Write the route yourself there and allow the `ingress` entity to `api` and `entry` in a CiliumNetworkPolicy. Enable scraping only for a trusted collector. Example overrides follow.

```yaml
web:
  origin: https://assistant.example.org
  proxyNamespace: private-ingress
  proxyLabels: {app: private-proxy}
metrics:
  enabled: true
  namespace: monitoring
  podLabels: {app: vmagent}
```

Metrics require private IPv4 pod addresses. Use the metrics ports of `wb-pip-api`, `wb-pip-gateway`, `wb-pip-worker`, `wb-pip-agent` and, if enabled, `wb-pip-triage`. Each uses port 9090 and path `/metrics`. Map them to the job names in the repository's [monitoring guide](../../metrics.md). Before opening access, check from authorized and unrelated pods that the selected peers can reach only their intended ports. Verify that a pod without matching labels cannot connect to PostgreSQL, NATS, the API or metrics. Repeat after changes to the CNI or namespace policies.

## Optional integrations

Enable `network.gatewayHTTPS` for cloud connectors or public HTTPS MCP endpoints. Enable `network.apiHTTPS` for voice or push. Configure these features before installation or via an upgrade. Additional keys belong in the same pre-existing Secret. Connector keys are projected into the gateway. Voice and push keys are projected into the API.

| Feature | Values | Additional Secret keys |
| --- | --- | --- |
| Google | `connectors.google`. Register `/oauth/google/callback` below `web.origin` | `google_oauth` containing the OAuth client JSON. For [several apps](../../web.md#google-oauth), put the files one after another |
| Gmail and Meet events | Google plus `connectors.meetTopic` and `connectors.meetSubscription` | `google_pubsub` containing the service account JSON |
| Apple Weather and Maps | `connectors.apple.team`, `keyID` and `weatherService` | `apple_maps_key` containing the .p8 file |
| Slack | `connectors.slack`. Register `/oauth/slack/callback` below `web.origin` | `slack_client_id`, `slack_client_secret` and optionally `slack_app_token` |
| GitHub, Linear and Notion | Corresponding flag under `connectors` | None |
| Home Assistant | `connectors.homeassistant`. For a private address also `network.homeAssistant.cidr` and `port` | None |
| T3 Code | `connectors.t3code`. [Share projects](../../t3code.md) after signing in | None |
| Discord, unofficial | `connectors.discord`. Discord may close accounts that use it. Read the [account risk](../../web.md#discord) first | None |
| Calls | `voice: true` | `live_voice_api_key` |
| APNs | `push.topic`, `push.keyID`, `push.sandbox`, and `push.team` if it differs from `connectors.apple.team` | `apns_key` |
| Hosted triage | `triage: shadow` or `filter` | `decisions_api_key`, projected only into triage |
| Triage with [another provider or your own server](../../connectors.md#another-provider-or-your-own-server) | Also `triageProvider.endpoint` and `model`. For a private address also `network.triage.cidr` and `port` | Optionally `triage_api_key`, projected only into triage instead of `decisions_api_key` |

Newlines in API key environment variables are significant. Use the exact values. Hosted triage and voice may incur provider charges. Bump `secretRevision` on rotation. Changing a Secret does not reset existing PostgreSQL login passwords. Coordinate those changes with the database administrator and regenerate matching NATS configuration when changing broker credentials.

### Models

`models` sets the model and reasoning effort for single kinds of work on the agent. Leave it empty for the recommended ones.

```yaml
models:
  wren: {model: gpt-6.3-astra}
  kite-complex: {effort: "off"}
```

The names are `pip` (Main Chat), `robin` (topics and follow-ups), `wren` (sorting updates), `kite` (research and checks), `kite-complex` (contradictory evidence and combined research), `owl` (memory), `lark` (briefs) and `jay` (browser), with the values of [the role settings](../../agents.md#configuration). Quote `"off"`, because YAML reads it as false.

### Moving an existing release to a separate gateway

During maintenance, stop the previous API and worker and verify your backup. Run the preparation command above on a protected copy of the original credentials. Update the existing Secret with the new `bus_gateway` and matching `nats.conf`, retaining every other key. Increase `secretRevision` and update the HTTPS settings above. Keep the settings PVC. The API mounts its access directory and the gateway mounts the connector directories. With ReadWriteOnce storage both pods must fit on the same node. Check that NATS restarted and the worker and gateway are ready before resuming use.

## Browser

`browser.enabled` adds a [Chromium that you open in Waddleby](../../browser.md). The chart of a release names its two images by digest. Three things are needed first.

1. Add `browser_token` and `chrome_token` to the Secret, each from `openssl rand -hex 32`.
2. Put [seccomp.json](../../browser/seccomp.json) on every node that can run the browser pod, as `profiles/waddleby-chrome.json` below the kubelet’s seccomp directory, usually `/var/lib/kubelet/seccomp`. Without the file the pod reports `CreateContainerError`. On Talos 1.14 use `machine.seccompProfiles`.
3. Allow user namespaces on those nodes. Talos sets `user.max_user_namespaces` to `0` by default. On Ubuntu the pods also need an AppArmor profile, which containerd gives them. See [Chrome’s sandbox](../../browser.md#chromes-sandbox).

If a node blocks the sandbox, the browser pod doesn’t become ready and its log says why.

The pods fit the `restricted` Pod Security Standard. The profile needs a block volume or a local one. On NFS two nodes can’t reliably tell whether the other still uses it, so after a crash the browser waits up to 80 seconds. `browser.userNamespace` also gives the browser its own user IDs, which needs Kubernetes 1.33 and a volume that isn’t NFS. `browser.runtimeClassName` selects a stronger runtime such as gVisor, which is untested. The network policies let the browser reach its proxy and DNS, and need a network plugin that enforces them.

## Usage settings

The API and worker use the same settings. Set these in your private values file before installation or upgrade.

| Setting | Default | Scope |
| --- | --- | --- |
| `usage.scheduledAI` | true | Scheduled AI work such as follow-ups, recurring tasks and research. Set false to pause it. Plain reminders still arrive. |
| `usage.connectorChecks` | true | Automatic checks when connected apps report changes. Set false to pause them. |
| `usage.triageMonthlyTokens` | 50000000 | Token allowance for screening, also with a `triageProvider`, from 0 to 1000000000. Zero skips scoring. |

Pip has no daily quota for scheduled work or notifications. It decides what is worth an interruption and sees what it already sent that day. Quiet hours still hold routine delivery. Charts up to v0.1.0-beta.5 used `usage.dailyAIRuns` and `usage.dailyUpdates`. Remove both keys before upgrading, because the chart rejects unknown values. If `dailyAIRuns` was 0, set `scheduledAI: false` to keep that work paused.

These settings do not cap foreground chat, all model usage or provider charges. Keep `triage: local` and `voice: false` unless you intend to use those services. See [operating checks](../../readiness.md).

## Maintenance and recovery

1. Use the **currently installed** chart and values with `helm upgrade pip "$chart" -n waddleby -f my-values.yaml --set maintenance=true --wait`. Confirm application pods and any migration jobs have exited. This keeps both data services online.
2. Back up the database and content at the same point. Include settings, agent registration, broker state and the original credentials in encrypted backups. Verify restoration in an isolated namespace before changing the installation.
3. Upgrade to the new chart with the new image digests and `--set maintenance=false --wait --wait-for-jobs --timeout 20m`. Check migration completion, readiness, sign-in and access to an existing file. If migration fails, stop application writers and investigate before retrying. Helm rollback does not reverse database migrations.
4. Helm-created claims carry a keep annotation. After uninstall, reuse the retained claims via each `storage.<name>.existingClaim` and the matching Secret. Deleting the namespace may delete storage. Never point two live releases at the same data.

## Validate changes

Run `python3 deploy/helm/test.py` with Helm and PyYAML installed. For Kubernetes schema checks, pipe `helm template pip deploy/helm/waddleby -f my-values.yaml` to `kubeconform -strict -summary -kubernetes-version 1.33.0`. These checks do not exercise the cluster's storage driver or network plugin.
