# 22 · The web app in its own container

**Accepted** on 29 December 2026. Replaces the part of [decision 02](02-repository.md) that builds the web app into the server.

The web app and the backend share one address and have separate releases. A proxy sends the paths in [routes.json](../../deploy/routes.json) to the backend and everything else to `web`, a container that holds only the built pages.

| Question | Answer |
| --- | --- |
| Who splits the paths | The included Caddy in Compose. In Kubernetes an HTTPRoute, and a small Caddy for port forwarding. Your own proxy can do it too. The backend forwards nothing |
| Why a Caddy in Kubernetes as well | The ChatGPT sign-in returns to `127.0.0.1`, so pages and API need one local address |
| Security headers | Each container sends its own. The policy of the pages lives only in app-web, next to the code that needs it, and holds behind every proxy |
| The web app is down | The Mac and iPhone apps and open tabs keep working. Caddy explains it to new visitors |
| The built-in web app | Removed. There is no installation without a proxy container, and an old copy would hide a missing update |
| The web app is down behind a Gateway | The route sends pages through `entry`, so the explanation is the same there. The API goes direct |
| Sign-in during an update | A one-time code carries it over the reload, see [below](#sign-in-during-an-update) |

## Versions

**The contract stays at v1. A field may go once two releases of the server and the web app have worked without it.**

- Any change raises the minor version. A removal also raises `x-oldest-client`.
- The server works with the last two web apps, and the web app with the last two servers. [window.mjs](../../contracts/client/v1/window.mjs) checks the contract and the [page test](https://github.com/Waddleby/app-web/blob/main/e2e/server.mjs) of each release opens the real versions. Outside this window the app says which side to update.
- A server refuses request fields it does not know, because ignoring a limit could do more than the owner asked. So a client sends a new field only if the server lists the feature.
- **A changed default** that an older client would show wrongly stays off until the client asks for it. In December a new Home Assistant connection shared all devices while web v0.16.0 said that none were shared.

The owner chose this on 29 December. It replaces the rule in [decision 19](19-widgets.md#settled-by-the-owner) that let fields go at once, and the one in the contract that asked for a new major version.

## Sign-in during an update

A tab has its session only in memory, so a reload would end it. When the owner chooses **Update**:

1. The tab sends everything unsent to the server over its session and gets a one-time code. That includes the identity of a message or decision whose answer was lost, so a retry never runs twice.
2. It writes only the code to its `sessionStorage` and reloads.
3. The new version removes the code before anything else runs, then trades it for a new session and the text. The old session ends.

The server keeps the text in memory for 20 seconds, never reads it and gives it out once. An earlier draft encrypted the text in the browser and stored it there. This is less code, and nothing private reaches the browser's disk. The server gets the same text anyway when the owner sends it.

The tab does not update while a call runs, something is being sent, or a message with files has no answer. It asks before it drops attached files, an open form or a side question. It offers only a version that fits this server.

**What can go wrong**

| Case | Result |
| --- | --- |
| The reload fails, or the web app is down | The code stays in this tab until the app loads or the tab closes. After 20 seconds it opens nothing |
| The reload is cancelled or takes longer than 15 seconds | The old page stops it, removes the entry and has everything as before |
| The server does not answer the handover | The page stops waiting after 10 seconds and has everything as before |
| The browser saves the tab and restores it later, or copies it | The code is used or expired, and the text is gone |
| The owner locks the session or changes the password meanwhile | The code stops working |
| The server restarts meanwhile | Sign in again. Unsent text is lost |

**What remains**

- Script in the page can use the session while the tab is open. That was so before, and it could now also request a code. The policy of the pages allows only their own scripts.
- A bad release of the web app could stay in a browser as a service worker after it was taken back. The included Caddy refuses to serve one. A proxy that splits the paths itself does not.
- A browser extension or a program with access to the browser's files and memory could take the code within these 20 seconds and use it before the tab does. The owner would then have to sign in again. It could read the session from memory as well.
- The code travels in a request body over the same connection as the session. It is not in an address, a cookie or a log.
- Whoever publishes a web app version runs code in a signed-in session. So a release needs a signed tag, and an installation names the image by digest. `deploy/web.py` and the backend release check the signature first.
