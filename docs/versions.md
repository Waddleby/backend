# Release inputs · 12 December 2026, Europe/Zurich

> The [Go implementation decision](decisions/01-server.md) supersedes Node server and queue proposals below. SwiftUI is the native client framework.

These are upstream stable pins checked for this design. [Machine-readable image lock](archive/images.lock.json) contains the same references. For every image below the registry reported a multi-platform index with Linux amd64 and arm64. Metadata inspection does not test execution. No project images exist yet. The packaging pipeline must substitute real, signed project index digests before distribution. Never turn the local test values into release defaults.

| Component | Pin and upstream evidence | Choice |
|---|---|---|
| Database | [PostgreSQL 19.0](https://www.postgresql.org/support/versioning/) | Supported through November 2031. Require `btree_gist`. Use the same major for the host, clients and recovery drills. |
| Similarity search | [pgvector 1.0.0](https://github.com/pgvector/pgvector/blob/v1.0.0/CHANGELOG.md) | Optional. No dependency in the DDL. Keep disabled until the optional image passes the same database smoke tests. |
| Server | [Node 26.15.0 LTS](https://nodejs.org/en/about/previous-releases), [TypeScript 7.0.2](https://github.com/microsoft/TypeScript/releases/tag/v7.0.2), [pnpm 12.29.0](https://registry.npmjs.org/pnpm/12.29.0) | Strict TS, ESM, frozen lock. Reject prerelease builds. |
| Libraries | [Fastify 5.12.9](https://registry.npmjs.org/fastify/5.12.9), [pg 8.23.1](https://registry.npmjs.org/pg/8.23.1), [pg-boss 12.41.0](https://pgboss.io/) | Recheck peer and engine compatibility in M1. |
| Agent | [Codex CLI 0.177.1](https://github.com/openai/codex/releases/tag/rust-v0.177.1) | Local CLI matches. Pin release artifacts and the [schema fingerprints](testing.md). |
| Base | [Debian 13.8 trixie](https://www.debian.org/releases/stable/), [Node slim](https://hub.docker.com/v2/repositories/library/node/tags/26.15.0-trixie-slim), [Postgres](https://hub.docker.com/v2/repositories/library/postgres/tags/19.0-trixie) | Match libc and CA behavior on both architectures. |
| Host | [Debian 13](https://docs.docker.com/engine/install/debian/) or [Ubuntu 26.04 LTS](https://docs.docker.com/engine/install/ubuntu/), [Docker Engine 29.10.2](https://docs.docker.com/engine/release-notes/29/) | Dedicated Linux amd64 or arm64. Stay on vendor security updates. |
| Compose | [v5.8.1](https://github.com/docker/compose/releases/tag/v5.8.1) | [Current Compose Specification](https://docs.docker.com/reference/compose-file/services/), no obsolete file version. Require include, profiles, health and completion conditions, secrets, tmpfs, limits, internal networks. Validated with both 5.5.0 and 5.8.1. |
| Optional access | [Tailscale 1.106.4](https://github.com/tailscale/tailscale/releases/tag/v1.106.4) | Userspace mode, optional. Verify non-root support before enabling its profile. |
| Browser, deferred | [Playwright 1.66.0](https://github.com/microsoft/playwright/releases/tag/v1.66.0), [Linux stable Chrome/Chromium line 159.0.8154.58](https://chromereleases.googleblog.com/2026/12/stable-channel-update-for-desktop_01009249016.html) | Playwright lists Chromium 160.0.8195.19. That bundled build differs from stable. Keep the image as a reference only. For future production require a stable Chromium distribution on both CPUs, refreshed pins and explicit Playwright compatibility tests. Do not ship the preview browser. |
| Apple | [Xcode 27.2](https://developer.apple.com/support/xcode/), [Swift 6.4.2 standalone](https://www.swift.org/install/macos/) | Build with the Xcode-bundled Swift 6.4 toolchain in Swift 6 mode. Speech API fixture checked against the iOS and macOS 27.2 SDKs in build 27B52. Record actual patch/build from CI. Standalone version is for package tests. No beta SDK. |

## Image indexes

Read [Docker Hub tag metadata](https://hub.docker.com/v2/repositories/library/debian/tags/13.8-slim) or use `docker buildx imagetools inspect REPO:TAG` against the public registry. Compare the top-level digest, then verify both platform entries.

```text
docker.io/library/node:26.15.0-trixie-slim@sha256:d1bc497dd8ceb2b022365a924f667bca16d1cfe64079911ede70f426a8346818
docker.io/library/debian:13.8-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
docker.io/library/postgres:19.0-trixie@sha256:4ea94de574c17f0372722806c949757050fbb1cd7648410fe45d6bba275cc00e
docker.io/pgvector/pgvector:1.0.0-pg19-trixie@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837
docker.io/tailscale/tailscale:v1.106.4@sha256:f35eb2bb8142b452a8f3bd04b163406200c3a28cb11437b539efdec9bad23a9c
mcr.microsoft.com/playwright:v1.66.0-noble@sha256:34fd38488e4367bb217f88795119f8f07eb2822ee8684d7f24d3430945319bbe
```

## Updates

Renovate opens weekly PRs for exact package versions, immutable tags and digest refreshes, with an expedited security lane. Reject prereleases and EOL lines. Resolve all generated references from one lock, including base stages, sidecars and deployment defaults. Treat changes to the digest of an unchanged tag as a review event. Group coupled dependencies. Never auto-merge Codex, database majors, or client protocol revisions.

Regenerate stable and experimental schemas and TS in a clean directory on Codex changes. Review method, default, permission, tool and auth differences. Run fixtures, denial cases and replay, both CPU builds, Compose smoke, host install, upgrade and restore before promotion. Produce OCI provenance, SPDX SBOMs, cosign signatures and a release manifest with the project image indexes. The manifest feeds the Compose release. Keep the prior compatible signed set for rollback.
