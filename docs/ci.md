# Backend CI and merge queue

Protect `main` with signed commits, linear history, resolved review threads, a squash-only merge queue and no bypasses. Require the GitHub Actions checks `conventional`, `test` and `integration`. The first checks [commit subjects](../CONTRIBUTING.md#pull-requests) and PR titles, including edits. The queue admits one PR at a time and rechecks the current title before the squash. Allow 40 minutes for checks. Do not enable a separate strict up-to-date requirement.

`WADDLEBY_MERGE_QUEUE=true` enables PR preflight and suppresses duplicate jobs on protected main pushes. Verify the active queue and checks before enabling it. Unset it before relaxing protections. A manual **Offline replay** always runs all jobs. Only the release workflow publishes artifacts. No workflow deploys the assistant.

## What runs

| Job | What it does | Required through |
| --- | --- | --- |
| `lint` | Module files, golangci-lint, `go fix` and vet. Types and tests of the [browser service](../browser/service/). For chart, release and workflow changes also the Helm policies and release packaging | `test` |
| `race` | Every Go test with the race detector, never from the test cache, and the client contracts | `test` |
| `database` | [chat-test.sh](../deploy/chat-test.sh): bus, API, Kotlin client and every database scenario | `integration` |
| `install` | [smoke.sh](../deploy/smoke.sh) for migration, backup and restore, and a fresh installation. Compiled in Docker like a source install | `integration` |

- The jobs run side by side. `test` and `integration` only collect the results, so the branch rules keep their names. A pull request runs `lint`. The queue runs everything on the prospective merge. A manual run always runs everything.
- `database` compiles on the runner, where the compiler cache is, and copies the binaries into the [same images](../deploy/compose/prebuilt.yaml). `install` starts from nothing, so a file missing from `.dockerignore` or a broken Dockerfile still fails before the merge.
- Every database scenario gets its own copy of a clean migrated database and its content files. The scenarios are listed by the test binary and run in parallel. A bus test or scenario that skips fails this job. In `race` and in a local `go test ./...` they all skip, because they need PostgreSQL and NATS.
- The `cache` job fills the module, compiler and linter caches on main, once a day and after a dependency change. GitHub shows a cache to other branches only if the default branch saved it. Pull requests and the queue read these caches and save none. A key covers the Go version and `go.sum`. Go and the linter check the content of every file they reuse, so an old cache costs time and cannot hide a failure. Release builds read none of them. A run without any cache takes less than three minutes.
- Two builds in different directories must give the same binaries. **Publish backend** checks that for each tag, build rehearsal and release.
- The [web app](https://github.com/Waddleby/app-web) has its own tests, container and releases. `window.mjs` refuses a contract that would break the last two releases, and `install` opens the last two web apps on this server. A new route fails `TestRoutesReachTheBackend` until it is in [routes.json](../deploy/routes.json), which Caddy, the chart and the proxy examples are made from.
- Required workflows have no trigger-level path exclusions. The scope script can skip expensive steps for prose and chart-only changes. It includes deletions and falls back to full checks if the event base is unavailable.
- `./deploy/check.sh` runs the same checks locally, apart from the Helm and Kotlin parts.

## Public repository checklist

- Use GitHub-hosted runners, a read-only default workflow token, and leave Actions approval of pull requests disabled. Require full commit SHA pins and allow only the pinned GitHub actions and Docker’s setup-buildx-action and login-action used here. Check organization policy first.
- Review history, existing logs, caches, artifacts and release assets for private data before publication. Enable secret scanning, push protection and dependency alerts where available. Keep access to logs and caches in mind when adding credentials.
- Require approval for all outside contributors' fork workflows as soon as the public setting is available. Check proposed workflow and script changes before approving. Keep untrusted code on `pull_request` without secrets or write privileges. Review changes to the workflow and its helper scripts as carefully as other privileged configuration.
- [Default-branch caches can be read by fork pull requests](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching). Cache only build dependencies, compiler and linter outputs. Keep enrollment data, runtime directories, credentials and test backups out of caches. Kotlin dependency checksums are verified on every build.

## Docker image tags

The **Publish backend** workflow builds the Linux AMD64 and ARM64 indexes for `ghcr.io/waddleby/backend` and `ghcr.io/waddleby/agent`. Both use the same tag policy. A release also builds `ghcr.io/waddleby/browser` and `ghcr.io/waddleby/browser-control`, which have only the last two tags. Their Debian packages for ARM64 are installed in an emulator. **Update the browser** runs every Monday and after each release, and moves the tag of the newest release, such as `ghcr.io/waddleby/browser:0.1.0-beta.18-chromium`, to a new build if Debian has a newer Chromium. It tests and signs the image first, and stops if the tested digest is not the one to sign. Each build also keeps a tag of its own, such as `0.1.0-beta.18-chromium-156.0.8078.170-1-deb13u1`. GitHub turns off a schedule after 60 days without a commit.

| Tag | Updated when |
| --- | --- |
| `sha-<40-character commit SHA>` | A protected main push passes through the configured merge queue. |
| `main` | Both commit images are signed and the commit is still the head of main. |
| `<version>`, for example `0.1.0-beta.15` | An approved, signed version is published. It matches the chart version, including numbered alpha, beta and release candidate versions. |
| `latest` | The highest stable semantic version is released. It stays absent until the first stable release. |

Main images copy in binaries that the runner cross-compiled with a cache only main can write. Release images compile from scratch inside Docker. Both run [deploy/build.sh](../deploy/build.sh), which gives the same files for the same commit and stamps. Files carry fixed timestamps, so unchanged files keep their layer digest and hosts do not download them again. Release images are pushed by digest and receive the version tag after signing.

Main publication requires `WADDLEBY_MERGE_QUEUE=true`. It does not create Git tags, charts or releases. The versioned release build embeds the release version. Moving aliases reuse the exact signed index digests. The two registry writes are independent. If a promotion fails, check both digests before using the alias. For reproducible installations use the digest pair from the release notes.

GitHub stores signed image attestations. BuildKit includes SBOMs and provenance in the image indexes. Existing `sha256-…` registry entries are signing metadata. Verify a main build with `gh attestation verify oci://ghcr.io/waddleby/backend@sha256:… --repo Waddleby/backend --signer-workflow Waddleby/backend/.github/workflows/release.yml --source-ref refs/heads/main --source-digest COMMIT`.

## The first release with a separate web app

This order is needed once. Delete this section afterwards.

1. Merge app-web and release it with `npm run release`. Make the package `ghcr.io/waddleby/web` public and pull it without signing in. Until then the `install` job of the backend cannot pass.
2. Merge the backend through the queue and release it with `deploy/release.sh`.
3. Merge the website change right after the release, so both go live together. Its scheduled build fails in between, because the old generator refuses the new layout. The published site stays as it is.
4. Update installations. A proxy that points at `chat` or `wb-…-api` changes in the same step, see [releases](../deploy/releases.md#the-first-release-with-a-separate-web-app).

## Publishing a backend release

`deploy/release.sh 0.1.0-beta.16 notes.txt` does steps 2 and 3 with one confirmation. It releases the current main. The downloads and the chart name the newest web app by digest, which an installation can change on its own.

1. Restrict creation of `v*` tags to administrators and block updates and deletion for everyone. Keep immutable releases enabled. Restrict the `release` environment to version tags. Keep trusted public SSH keys in the repository Actions variable `RELEASE_SIGNERS` in OpenSSH allowed-signers format, one line per key, for example `maintainer namespaces="git" ssh-ed25519 AAAA…`. Keep private keys off the runner.
2. Use **Publish backend** on main with an empty input for a build rehearsal. To prepare a release, choose a reviewed commit on main and sign an annotated tag with an allowed SSH key. Put highlights and upgrade steps in the message body, which becomes the top of the release notes. Use `git tag -s vX.Y.Z COMMIT -F notes.txt --cleanup=verbatim` with `Waddleby vX.Y.Z` as the first line and push only that tag. Prereleases accept `-alpha.N`, `-beta.N` and `-rc.N`. A tag push verifies the signature, signed name and direct target and builds both platforms without publishing.
3. Run **Release checks** with the same commit, for example `gh workflow run release-checks.yml -f commit=SHA`. Do not publish unless its job `result` says **Ready to release** for exactly this commit. It tests the browser service with the Chromium of the release on AMD64 and ARM64, opens a public page in an installed browser, both after a switch from an older one and in Kubernetes with enforced network rules, the bus and database with the race detector and the offline evals.
4. Check the rehearsal. Run **Publish backend** manually on that tag, entering the complete reviewed 40-character commit SHA as `approved_commit`. This authorizes publication. The workflow repeats the full CI suite, verifies the approval and signature again, then publishes the images, checks the chart by pulling it back, signs provenance and publishes the [verified downloads](../deploy/releases.md) from a draft.
5. If a run fails before the release appears, read the log and run it again on the same tag with the same commit. It rebuilds the images and replaces an unreleased chart. Once a release or draft exists, the workflow refuses that version. Never move a Git tag. Use a fresh version for corrections. [GHCR defaults new packages to private](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry). Before announcing the first release, explicitly make the backend, agent, browser, browser-control and charts/waddleby packages public and test unauthenticated installation.

### If the binaries differ

A tag push, a rehearsal and a release each build the binaries twice in `reproducible`. If that job is red, `publish` is skipped and nothing was published.

- **A download, network or runner error:** choose **Re-run failed jobs** on the same tag and commit.
- **`Binary files … differ` or `Only in …`:** the build depends on something besides the commit. Do not repeat the run until it passes. Build twice in different directories as [reproducible.sh](../.github/ci/reproducible.sh) does, compare `go version -m` of both files and look for a path, time or random value in them. Fix it in a pull request and release a new version. Never move the tag or take `reproducible` out of what `publish` needs.
