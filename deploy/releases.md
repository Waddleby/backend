# Install a versioned release

Download the [newest release](https://github.com/Waddleby/backend/releases) for Linux AMD64 or ARM64. The Compose download and the Helm chart pin the same image indexes by digest. No Git checkout or Go compiler is required. For a custom build, follow the [source installation](web.md#first-install).

## Docker tags

Both `ghcr.io/waddleby/backend` and `ghcr.io/waddleby/agent` use `main` for development and `sha-<full commit SHA>` for a specific main build. Published versions use the chart version, without the leading `v` of the Git tag. The first beta, `v0.1.0-beta.1`, keeps its original tag. Only stable releases update `latest`. Until the first stable release, specify a version explicitly. The Compose and Helm downloads pin exact digests for all images. `ghcr.io/waddleby/browser` and `ghcr.io/waddleby/browser-control` for the [optional browser](browser.md) exist only for published versions, under the same version.

## Verify the downloads

Use the GitHub CLI, Docker Compose v2.24.4 or newer, Python 3 and a SHA-256 checker. Choose a published tag, including the leading `v`. The commands below select the newest one. Use a fresh directory for each download.

```sh
set -eu
tag=$(gh release list --repo Waddleby/backend --limit 1 --json tagName --jq '.[0].tagName')
repo=Waddleby/backend
mkdir "downloads-$tag"
cd "downloads-$tag"
gh release download "$tag" --repo "$repo"
gh attestation verify SHA256SUMS --repo "$repo" \
  --signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/$tag"
sha256sum --check SHA256SUMS
tar -xzf "waddleby-$tag.tar.gz"
cd "waddleby-$tag"
```

Stop if verification fails. The signed checksum file covers both archives and all eight platform-specific SPDX inventories. To verify a registry artifact, copy its complete digest reference from the release notes and use `gh attestation verify oci://ghcr.io/waddleby/backend@sha256:… --repo Waddleby/backend`. Substitute the agent or chart path and its digest as needed.

## Docker Compose

For a fresh installation on a single host, run the installer in the extracted directory. Keep this directory private. The default port binds to loopback. For HTTPS, configure the [Caddy overlay](web.md#https-with-caddy) in your private `.env` before starting. Use the bundled Compose files for this install. The website generator targets source builds.

```sh
python3 deploy/install.py
```

The installer pulls the pinned images without a local build. Use `python3 deploy/install.py --status` to check readiness afterward. Existing database volumes require the upgrade path below.

Open http://127.0.0.1:8080 on the server, or your configured HTTPS address. Retrieve the temporary password privately with `docker compose logs chat`. Check that `/readyz` returns HTTP 204. Keep the original credentials, project name and overlays for upgrades.

## Kubernetes

Use the [Helm guide](helm/waddleby/README.md) for namespace isolation, storage, networking and the existing Secret. The extracted directory contains the credential generator. Skip the image build and use the verified chart adjacent to the extracted directory. Keep image overrides out of your values file to use the pinned defaults.

```sh
chart="../waddleby-${tag#v}.tgz"
helm template pip "$chart" -n waddleby -f my-values.yaml >/dev/null
helm install pip "$chart" -n waddleby -f my-values.yaml --wait --wait-for-jobs --timeout 20m
```

Alternatively, fetch that chart with `helm pull oci://ghcr.io/waddleby/charts/waddleby --version "${tag#v}"` in the downloads directory and verify its checksum before use.

## Update only the web app

The web app has its own [releases](https://github.com/Waddleby/app-web/releases). Changing it restarts nothing else, touches no data and keeps everyone signed in. An open tab offers the new version.

For Compose, `deploy/web.py` finds the newest release, checks its signature and writes the digest to `.env`. Add a version such as `0.20.1` to choose another one.

```sh
python3 deploy/web.py
docker compose up -d web
```

For Kubernetes copy the image with its digest from the release notes and check it before you set `images.web` and run `helm upgrade`:

```sh
version=v0.20.1 image=ghcr.io/waddleby/web@sha256:…
gh attestation verify "oci://$image" --repo Waddleby/app-web \
  --signer-workflow Waddleby/app-web/.github/workflows/release.yml --source-ref "refs/tags/$version"
```

To go back, choose the previous version. When you update a packaged server, remove `WADDLEBY_WEB_IMAGE` or `images.web`, because the release brings a web app that was tested with it.

## The first release with a separate web app

- **Compose without a proxy of your own:** follow the upgrade steps below. The new `compose.yaml` starts `web` and Caddy, and the address stays the same.
- **Compose with the HTTPS overlay:** the same. Caddy now also listens on `127.0.0.1:8080`, or on `WADDLEBY_PORT`.
- **A proxy that used `127.0.0.1:8080`:** nothing changes for it.
- **A proxy that used `chat:8080`:** point it at `caddy:8080` or [split the paths](web.md#your-own-proxy). Until then it shows a page that says so.
- **Kubernetes:** send your proxy to `wb-RELEASE-entry:8080`, set `web.parentRefs` for a Gateway, or route both services yourself. Port forwarding now uses `service/wb-RELEASE-entry`.

To go back, use the steps below with the previous release, which has the web app built in. Undo the change to your proxy too. For Compose add `--remove-orphans` to `docker compose up`, or `web` keeps running and, without the HTTPS overlay, the new Caddy keeps the port. For Kubernetes first remove `images.web`, `images.caddy`, `web.parentRefs`, `web.routeAnnotations`, `web.entry`, `resources.web` and `resources.entry` from your values. The older chart refuses values it does not know.

## Upgrade and rollback

1. Read the release notes and [migration requirements](README.md). Download and verify the next version in a separate directory. Keep the previous archives, configuration and image digests. Schedule downtime.
2. Stop writers. For Compose, use the [paired backup procedure](content.md#paired-backup) and leave writers stopped by omitting its final restart. Preserve PostgreSQL, content, broker state, credentials, custom skills, provider registration and settings volumes together. Rehearse restoration in isolation.
3. For Compose, keep the same project name and storage. Transfer your protected `private/`, `.env`, local skills and any required overrides into the new directory with their original permissions. Review relative paths and make sure overrides do not replace the pinned images. Run `python3 deploy/prepare.py`, `docker compose config --images`, `docker compose pull` and `docker compose up -d --no-build --wait --remove-orphans`. The last option stops containers that the new version no longer has. Do not run two versions against the same workspace. An installation from source runs `python3 deploy/web.py` first, which picks a signed web app, and then builds and starts with `docker compose up -d --build --wait --remove-orphans`. If you update in the same directory, also run `docker compose up -d --force-recreate caddy`, because Compose does not notice that only its files changed.
4. For Kubernetes, use [maintenance mode](helm/waddleby/README.md#maintenance-and-recovery) on the installed chart before backup. Upgrade using the verified new archive, the same release name and namespace, reviewed values and `--wait --wait-for-jobs`.
5. Verify migration completion, readiness, sign-in and an existing attachment before resuming traffic. If a migration ran or its status is unclear, stop writers and restore the matching pre-upgrade data and configuration before starting the previous version. Reverting images or running `helm rollback` alone cannot reverse data migrations. A restore discards writes since the snapshot.
