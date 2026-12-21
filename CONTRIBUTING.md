# Contributing to Waddleby

The backend is a single-owner Go service. Read [AGENTS.md](AGENTS.md) for package and storage boundaries. File a [private security report](SECURITY.md) for security issues. For other bugs, describe a reproducible case with fictional accounts and the expected behavior.

## Local checks

Use the Go version in [go.mod](go.mod). Work from a fresh clone, separate from any running installation. The integration scripts prepare files under `private/` and create temporary Docker Compose projects.

```sh
go mod tidy -diff
go fix -diff ./...
go vet ./...
golangci-lint run ./...
go test -race ./...
```

For changes to SQL, storage or the wire protocol, run the relevant [integration checks](README.md#development) and [contract checks](contracts/README.md). Test cancellation, retries, recovery and permissions when they affect the change. Never edit a released migration. Add a migration and update the checksum manifest.

## Pull requests

Sign commits with a key verified by GitHub. Use a [Conventional Commit](https://www.conventionalcommits.org/en/v1.0.0/) subject for each commit and the PR title, for example `fix(chat): preserve drafts on reconnect` or `feat(api)!: replace the upload format`. The optional scope is lowercase. Use `feat`, `fix`, `perf`, `refactor`, `docs`, `test`, `build`, `ci`, `style`, `chore` or `revert`. Rebase instead of adding merge commits. The queue squashes the PR with its title.

Keep the change focused. Explain the owner-visible result, any migration or rollback steps, and how you tested it. Use synthetic inputs. Never submit local configuration, enrollment codes, captures or account data. Live model calls and provider writes require separate approval. The [CI guide](docs/ci.md) describes the required checks and release process.

Maintain technical runbooks here. Edit public guides and the browser setup generator in [Waddleby/website](https://github.com/Waddleby/website). When changing Compose profiles, Helm defaults or exported contracts, include the backend revision that the website should import.
