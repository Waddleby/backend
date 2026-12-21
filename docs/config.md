# Historical installation study

> This document includes the [archived deployment study](archive/). Use the [project README](../README.md) and [current operations guide](../deploy/README.md) for the runnable prototype.


**Status.** This is a deployment design with a concrete [Compose file](archive/compose.yaml), SQL bootstrap, host preflight and restoration test. The assistant and agent binaries, signed release images and in-service doctor are M1 work. No released registry names or invented image hashes. Today you can validate the specimen without a daemon, login or secrets from this directory.

```sh
python3 archive/deploy/doctor.py --offline
```

That command uses the locked Node and Debian references as **parser inputs only**, never starts them and never writes them to .env. [Verified checks](testing.md) list exactly what ran. The following installation path is the release acceptance contract.

## Start with just the database

[compose.db.yaml](archive/compose.db.yaml) is a standalone database project included by the main Compose file. It requires only the pinned public Postgres image and locally generated files. It is the first build target. On the prepared Linux host in an empty project, run these commands from the directory containing both manifests.

```sh
python3 deploy/prepare.py
docker compose -f compose.yaml config --quiet
docker compose -f compose.yaml up -d --wait postgres
docker compose -f compose.yaml run --rm migrate
docker compose -f compose.yaml exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d assistant < deploy/checks.sql
```

A successful check ends in ROLLBACK and leaves the schema in place. Both manifests use the same project and volume by default. The main stack can reuse this database. Do not run the fixture assertions against a populated installation. The standalone manifest has been parsed. Container boot on a Linux machine remains an M1 acceptance test.

## Prepare the box

Use a dedicated physical machine or Linux VM with a supported vendor kernel, cgroup v2, systemd, time synchronization, local SSD and encrypted storage. Target [Debian 13](https://docs.docker.com/engine/install/debian/) or [Ubuntu 26.04 LTS](https://docs.docker.com/engine/install/ubuntu/), kernel 6.12 or newer as our test floor. Use [Docker Engine](https://docs.docker.com/engine/release-notes/29/) and its Compose plugin directly on the host. [Pinned versions](versions.md) apply to both CPU architectures. macOS and iOS are clients only.

| Planning estimate | CPU | RAM | SSD excluding independent backups |
|---|---|---|---|
| Single owner, one agent, no local model | 4 cores | 8 GiB | 80 GiB |
| Heavier imports or future single browser | 6–8 cores | 16 GiB | 160 GiB |

Measure real database growth, restore time and peak RAM before accepting large imports. Put the verified release under `/srv/assistant` owned by a host administrator. Put Docker's data root and container storage on local ext4 or XFS, not a network mount. Keep `/var/backups/assistant` on a separate local filesystem where possible, sized for 14 compressed dumps plus a restore rehearsal. Reserve at least 10 GiB and 10% free on each. Store a second encrypted copy off the box. A local disk and another volume on that disk share a failure domain.

Use the distribution-specific Docker installation page above to enable its signed apt repository. Install `docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin python3 age rclone`. Pin Docker packages to the tested release. Enable Docker at boot. Restrict daemon membership to administrators. Keep unattended distribution security updates on and schedule reboots after a verified backup. Never let a generic container updater replace a signed release. See [ADR 11](decisions/11-deployment.md) for rootless and recovery decisions.

### Private networking

Prefer host [Tailscale Serve](https://tailscale.com/kb/1312/serve). Enroll the host, Mac and phone in the owner's tailnet. Require device authorization, DNS, a valid HTTPS name and a policy allowing only the owner to reach the host's TCP 443. Proxy to `http://127.0.0.1:8080` with WSS upgrades. Set the exact HTTPS origin in config and pair each device separately. From outside the home both clients need a functioning tailnet route, DNS and TLS. Push does not confer access. No public ingress or router forwards. Keep host inbound deny-by-default for IPv4 and IPv6. Limit administrative access to a private management path. Verify [Docker's packet filtering](https://docs.docker.com/engine/network/packet-filtering-firewalls/) independently of the host firewall. Never publish 5432 or a sandbox port.

Optional `tailscale` profile uses userspace networking, [Serve config](archive/deploy/serve.json) and an individually scoped ephemeral node key instead of a privileged tunnel. It is opt-in pending non-root image and re-enrollment tests. Choose exactly one Serve endpoint. The `maintenance` profile contains the dump client. Call uses device speech and the existing WSS connection. No audio service, microphone access, extra model secret or voice profile is needed on Linux. Do not enable all profiles at runtime.

## Newcomer path after the first release

1. Copy the signed release directory to `/srv/assistant`. Verify the release manifest and publisher identity before running anything. As administrator set up the host, then create local configuration once.

```sh
cd /srv/assistant
systemctl enable --now docker
install -d -m 0700 /var/backups/assistant
python3 deploy/prepare.py
tailscale serve --bg http://127.0.0.1:8080
```

2. Set both complete signed image references and Serve URL in `.env` from the release manifest and tailnet. Use fixture mode for the first boot. Keep `secrets.env` broker-only and `agent.env` agent-only. Keep the generated database login files and broker key. Install the backup timer below and set up storage before enabling ongoing reads.
3. Run the checks and start the core. The migrator must exit zero. One-off jobs are outside the long-running health set.

```sh
python3 deploy/doctor.py
docker compose config --quiet
docker compose pull
docker compose up -d
docker compose ps --all
docker compose exec broker assistant pair
```

4. Pair the app using the console QR. On a personal installation set `ASSISTANT_RUNTIME=live`, confirm personal use, rerun `docker compose up -d` and choose **Sign in with ChatGPT** in the app. Complete the Codex device-code flow. Alternatively set `ASSISTANT_CODEX_AUTH=api-key`, supply the key via `agent.env` or its file, then recreate. Do not send a key over chat. A healthy installation without an account stays ready for setup but shows inference blocked. Do not turn on real sources before the offline pilot.
5. Verify the backup and then run both checks. The release criterion is zero exit status, fresh database coverage, matched schema and runtime versions, working private sync, a successful fixture round-trip, an available authentication mode and a recent off-box backup. Doctor never signs in, sends a push or calls a model.

```sh
systemctl start assistant-backup.service
python3 deploy/doctor.py --running
docker compose exec broker assistant doctor
```

## Configuration contract

[config.schema.json](../contracts/config.schema.json) validates a logical install after defaults, before secret resolution. All settings are strings. Use the schema to generate the three example files and per-service checks. A host validator checks names, types, dependencies and file existence. No process needs the entire resolved configuration. Reject unknown application keys. A secret takes either its direct name or `NAME_FILE`, never both. Read one UTF-8 value, strip one final newline, reject empty. Mount additional file secrets explicitly under `/run/secrets` in an override for **only** the named service. Direct values can be visible to host administrators. Never log the resolved environment or print unrestricted Compose config with real env files.

| File or input | Values, default and consumer |
|---|---|
| [.env](archive/.env.example) | Required `ASSISTANT_IMAGE`, `ASSISTANT_AGENT_IMAGE` in tag@sha256 form and `ASSISTANT_PUBLIC_URL`. Public settings are allowlisted into services. Separate Docker config from app settings. |
| Runtime | `ASSISTANT_RUNTIME=fixture` or live. `ASSISTANT_CODEX_VERSION=0.177.1` is fixed by release. `ASSISTANT_CODEX_AUTH=chatgpt` or api-key. `ASSISTANT_PERSONAL=true` in the personal example. Require explicit owner confirmation. `ASSISTANT_MODEL` empty selects an available default. |
| Behavior seeds | `TZ=Europe/Zurich`, `ASSISTANT_DEFAULT_BRIEF_TIME=07:30`, `ASSISTANT_DEFAULT_QUIET_HOURS=21:00-07:30`, `ASSISTANT_DEFAULT_DAILY_USD=10` for keys, `ASSISTANT_DEFAULT_BACKGROUND_PCT=60`. Seed once. Owner changes live in Postgres. |
| Delivery and diagnostics | `ASSISTANT_PUSH_MODE=none` or relay with HTTPS `ASSISTANT_PUSH_RELAY_URL` and signing key. `ASSISTANT_LOG_LEVEL=info`. `OTEL_EXPORTER_OTLP_ENDPOINT` empty disables export. Restrict configured telemetry to a trusted sink and sanitized counters. |
| [secrets.env](archive/secrets.env.example) | Broker only. `ASSISTANT_SECRET_KEY_FILE` points to generated broker_key. Optional paired `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`, paired `SLACK_APP_TOKEN` and `SLACK_USER_TOKEN`, `ASSISTANT_RELAY_SIGNING_KEY`. Never pass to app or model. |
| [agent.env](archive/agent.env.example) | Empty for managed login. In API-key mode use `OPENAI_API_KEY_FILE=/run/secrets/model_key` or `OPENAI_API_KEY`. No fallback between modes. |
| [Local initialization](archive/deploy/prepare.py) | Generates distinct random database secrets and 32-byte hex broker key. Empty model and Tailscale files carry no credential. Root-owned 0700 parent allows Compose bind-mounted files to remain readable by different numeric UIDs. Write replacements atomically with the same modes then recreate affected containers. Keep env files 0600. |

Never commit `private/` or generated env files. Compose secrets mount files, not an encrypted vault. Save the broker key and connector recovery instructions in a separate encrypted store. The generated app, broker, work and queue database settings are passwords for fixed logins at `postgres:5432/assistant`. Admin is mounted only in postgres and migrate, dump only in migrate and dump. Changing a password file alone does not rotate a live role. Coordinate ALTER ROLE through the administrator, replace the file and recreate the consuming service. Test reconnect before retiring old material.

## Images, boot and shutdown

- Multi-stage builds on pinned Debian slim. Install with frozen pnpm lock in a build stage, compile TypeScript, copy production dependencies and compiled files to the pinned Node slim runtime. Build the agent separately with the matching Linux Codex artifact, supervisor, CA certificates and distro bubblewrap. No compiler, package manager caches, shell-based health probe or application source tree in runtime layers. Record source revision, licenses, version and build time using OCI labels, fix SOURCE_DATE_EPOCH, verify upstream checksums. Build both Linux platforms natively in CI. Track compressed bytes per architecture and review regressions above 10%. Publish signed indexes, provenance and SBOMs.
- App images run UID:GID 10001, dedicated socket directories precreated owner 10001 mode 0700 **in every image that mounts them** to initialize empty named volumes correctly. Mount consumers read-only. Use mode 0600 sockets, stale socket replacement and peer checks. Precreate auth and journal paths the same way. Agent needs sandbox helpers and a temporary writable home. A future browser needs renderer libraries, fonts, private temporary profiles and bounded shared memory. Never add them to the general server image.
- Drop all capabilities, no-new-privileges, default seccomp, non-root, read-only root, bounded tmpfs, PID, memory and CPU. Keep PostgreSQL data and auth on distinct volumes. Local log rotation plus structured JSON with service, timestamp, level, opaque correlation ID, duration and code. No content or tool arguments. The only persistent agent material is Codex-managed auth. Keep run homes on tmpfs.
- DB readiness gates the [migration](archive/deploy/migrate.sh), which takes an advisory lock, verifies the bootstrap checksum and provisions roles. Broker starts only after success. Broker readiness requires compatible schema and its local listeners, never an already signed-in agent. Agent depends on egress. App depends on broker. Worker needs both. Reconnect with backoff after restart. Compose dependencies do not continuously supervise failures.
- Each first-party daemon has loopback `GET /healthz` for process progress and `/readyz` for local dependencies. Use CLI probes in [compose.yaml](archive/compose.yaml). On SIGTERM withdraw readiness, stop claims, finish short transactions, interrupt active turns, classify ambiguous writes, flush state and exit within 35 seconds. PostgreSQL has 90 seconds. After reboot Docker restarts long-lived services unless intentionally stopped. Recheck schema and run lease, delivery, cursor and operation repair on every boot. A failed migration must block incompatible services. Never infer that an in-flight write failed after power loss.

## PostgreSQL and recovery

The official [Postgres image](https://github.com/docker-library/docs/blob/master/postgres/README.md) uses a parent data volume at `/var/lib/postgresql` with PGDATA explicitly at `19/docker` beneath it. Test the upstream volume owner UID 999 on both target platforms. SCRAM host auth, data checksums, fsync, synchronous commit and full-page writes stay on. Initial 2 GiB container limit, 512 MiB shared buffers, 4 MiB work_mem per operation, 96 MiB maintenance memory, 2 GiB max WAL target and 50 connections. Tune with actual memory and checkpoint measurements. Limit app pool to 6, broker 8, work 4 and queue 4. Leave space for backup, repair and administration. No external pooler. Use the dedicated queue schema. Optional vectors require a tested PG19 image and explicit `CREATE EXTENSION vector`. Core DDL uses only btree_gist.

### Nightly backup

Use [backup.sh](archive/deploy/backup.sh) with [the service](archive/deploy/assistant-backup.service) and [timer](archive/deploy/assistant-backup.timer). Set `BACKUP_RECIPIENT` to an age public recipient and `BACKUP_REMOTE` to a dedicated rclone NAS or S3-compatible prefix in root-only `/etc/assistant/backup.env`. Configure rclone for the service account. Put the private decryption key elsewhere. Install both units in `/etc/systemd/system/`, run `systemctl daemon-reload` and `systemctl enable --now assistant-backup.timer`. The dump account has broad read-only access, never mount it in a running app. Stream [pg_dump](https://www.postgresql.org/docs/19/app-pgdump.html) custom format into age with pipefail, copy off-box and verify remote bytes. Keep 14 daily snapshots by host retention job and bucket lifecycle. Retention automation and alerts are an M1 gate. Alert if no verified copy in 26 hours. Recovery point target 24 h, recovery time target two hours, both unmeasured.

The same dump contains persona history, topic metadata, messages, avatar and attachment revisions and the underlying `bytea` values. No separate file volume is required. Allow for 2 GiB of distinct [file content](decisions/13-files.md) plus WAL, indexes and temporary copies. Assume little compression on images. At that cap 14 snapshots can consume 28 GiB for files alone. Monitor both the distinct-byte sum and filesystem headroom. Never log file contents or user filenames.

The external deletion log must outlive the dump. Replicate a signed, encrypted append-only journal independently on every forget. Keep its latest acknowledged watermark separately. Disable serving on restore until it is replayed. Do not back up Codex auth, tmpfs, queues or Docker socket volumes.

### Restore into a clean installation

1. Fence the old installation. Keep all app, worker, broker and outbound network paths closed. Provision a **new** project name and fresh volume in an isolated directory. Restore the independent broker key and newest verified forget journal. Provision fresh DB secrets, start only postgres and run migrate to recreate global roles. Never restore into the populated bootstrap database.
2. Verify the encrypted file checksum before decrypting. Create an empty scratch database. Run these commands from the recovery project with Bash pipefail. The default local Unix socket inside this image accepts its OS database owner.

```sh
set -o pipefail
docker compose -p recovery -f compose.yaml up -d --wait postgres
docker compose -p recovery -f compose.yaml run --rm migrate
docker compose -p recovery -f compose.yaml exec -T postgres createdb -U postgres -T template0 recovered
age --decrypt -i "$AGE_IDENTITY" "$VERIFIED_DUMP" |
  docker compose -p recovery -f compose.yaml exec -T postgres pg_restore -U postgres --exit-on-error --single-transaction --no-owner -d recovered
docker compose -p recovery -f compose.yaml exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d recovered < deploy/checks.sql
```

3. Confirm the same checkpoint, row counts and sample records. Require zero rows from `SELECT digest FROM assistant.blobs WHERE digest <> sha256(bytes) OR size_bytes <> octet_length(bytes)`. Check restored file foreign keys and sample both an avatar and a draft or message attachment. The dump preserves object grants. It excludes pg-boss. Recreate its empty schema with only assistant_queue usage/create. In the isolated project rename the unused bootstrap database aside and the recovered one to assistant while disconnected. Reapply database CONNECT privileges and search path from migrate. Do not rerun bootstrap DDL over restored data.
4. In network-disabled recovery mode replay the external deletion log including deleted file references and orphaned bytes, rotate sync epoch and sessions, invalidate pre-restore approvals, rebuild wake jobs, mark dispatching and submitted-but-unconfirmed work unknown. There may be actions **after** the last dump. Keep dispatch disabled until source reconciliation and owner review cover the gap. Verify with doctor, then switch the private endpoint and re-pair. [The local test](../deploy/smoke.sh) covers the SQL round-trip only.

For a major upgrade rehearse this same process using the target major's dump client against the old server and a fresh target data volume. Verify extensions, role ACLs, collations, restored counts, ANALYZE, replay and downtime. Stop writes, take a final backup, migrate, then cut over once. Retain the old read-only volume for rollback only until the new server accepts writes. After that use forward recovery. Never repoint a new major at an old data directory.

## Doctor and operations

[doctor.py](archive/deploy/doctor.py) is an initial host check. Offline it renders all profiles without secrets. On Linux it also checks distro, kernel, cgroup v2, time sync, disk, backup target, Docker and seccomp, file presence and permissions. It reports optional virtualization and namespace facilities. `--running` checks timer and core health. It is not a full host certification.

M1 must extend doctor with signed image verification, distinct UID and socket ownership, DB version, migration and privilege checks, [nested sandbox probes](threat-model.md), effective firewall and egress tests, Tailscale TLS and WSS reachability, remote backup age, deletion log checkpoint, restore rehearsal date and queue health. Check live behavior from the same restricted container configuration. A host binary existing is insufficient. Test an external client separately. Emit actionable failures and a JSON report. Run at boot and after upgrades. Monitor data, container and backup filesystems every five minutes. Warn at 80%, stop imports at 90%, reserve room for WAL and alert on inode exhaustion. Keep recovery and owner controls available.
