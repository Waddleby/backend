# 02 · Repository boundaries

**Accepted.** Each repository builds independently. Local directory names do not determine release URLs.

| Repository | Owns |
| --- | --- |
| [backend](https://github.com/Waddleby/backend) | Go services, connectors, migrations, deployment manifests, runbooks and versioned contracts |
| [app-web](https://github.com/Waddleby/app-web) | Browser client and the bundle the backend embeds |
| app-apple | macOS and iOS clients |
| meet-extension | Optional Chromium companion |
| [website](https://github.com/Waddleby/website) | Landing page, guides and the browser configuration generator at [waddleby.app](https://waddleby.app/) |

The backend pins app-web in `go.mod` like any other module, so the checksum database covers the bundle and an installation keeps one address. Dependabot proposes each release, and the merge queue tests the pair. For a change that spans both, merge a backward-compatible API change here first, then release the client. To try them together, run `npm run build` in app-web and `go work init . ../app-web` here. Git and Docker ignore `go.work`.

Connectors stay in the backend for now. They share the gateway's permission checks and event journal.

The website imports an allowlist of files from a pinned backend revision. Refresh the snapshot in the website repository when a deployment template or public reference changes. Keep operator secrets and generated private files outside both source trees.

The [chat protocol](../../deploy/chat.md) belongs to the backend. Preserve compatibility with installed clients when adding fields. Update the client’s decoder and stub fixtures before removing or changing an existing field. For joint testing on a Mac, run these commands from the backend checkout.

```sh
export WADDLEBY_APP_DIR=/absolute/path/to/app-apple
sh deploy/chat-test.sh
sh deploy/replay-test.sh
```

The replay compares against the versioned [supplier trace](../../contracts/supplier-week.json). When `WADDLEBY_APP_DIR` is set, it also compares the app’s bundled snapshot.
