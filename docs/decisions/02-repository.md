# 02 · Repository boundaries

**Accepted.** Each repository builds independently. Local directory names do not determine release URLs.

| Repository | Owns |
| --- | --- |
| [backend](https://github.com/Waddleby/backend) | Go services, connectors, migrations, deployment manifests, runbooks and versioned contracts |
| [app-web](https://github.com/Waddleby/app-web) | Web app and its container |
| app-apple | macOS and iOS clients |
| meet-extension | Optional Chromium companion |
| [website](https://github.com/Waddleby/website) | Landing page, guides and the browser configuration generator at [waddleby.app](https://waddleby.app/) |

The web app has its own container and releases, see [decision 22](22-web-container.md). Neither repository pins the other. A change that spans both can merge in any order, because each side works with the last two releases of the other. To try them together, run `npm run dev` in app-web against a local server, or set `WADDLEBY_WEB_IMAGE` to a local build.

Connectors stay in the backend for now. They share the gateway's permission checks and event journal.

The website imports an allowlist of files from a pinned backend revision. Refresh the snapshot in the website repository when a deployment template or public reference changes. Keep operator secrets and generated private files outside both source trees.

The [chat protocol](../../deploy/chat.md) belongs to the backend. Preserve compatibility with installed clients when adding fields. Update the client’s decoder and stub fixtures before removing or changing an existing field. To test the Apple client against this backend on a Mac, run this from the backend checkout.

```sh
export WADDLEBY_APP_DIR=/absolute/path/to/app-apple
sh deploy/chat-test.sh
```

It covers sending, memory, schedules, questions and records over two WebSocket clients. CI does not run it.
