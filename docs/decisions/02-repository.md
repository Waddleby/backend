# 02 · Repository boundaries

**Accepted.** Each repository builds independently. Local directory names do not determine release URLs.

| Repository | Owns |
| --- | --- |
| [backend](https://github.com/Waddleby/backend) | Go services, web client, migrations, deployment manifests, runbooks and versioned contracts |
| apple | macOS and iOS clients |
| meet-extension | Optional Chromium companion |
| [website](https://github.com/Waddleby/website) | Landing page, guides and the browser configuration generator at [waddleby.app](https://waddleby.app/) |

The website imports an allowlist of files from a pinned backend revision. Refresh the snapshot in the website repository when a deployment template or public reference changes. Keep operator secrets and generated private files outside both source trees.

The [chat protocol](../../deploy/chat.md) belongs to the backend. Preserve compatibility with installed clients when adding fields. Update the client’s decoder and stub fixtures before removing or changing an existing field. For joint testing on a Mac, run these commands from the backend checkout.

```sh
export WADDLEBY_APP_DIR=/absolute/path/to/the/apple-checkout
sh deploy/chat-test.sh
sh deploy/replay-test.sh
```

The replay compares against the versioned [supplier trace](../../contracts/supplier-week.json). When `WADDLEBY_APP_DIR` is set, it also compares the app’s bundled snapshot.
