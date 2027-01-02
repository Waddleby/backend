# Web setup and settings

Use Docker Compose v2.24.4 or newer, Python 3 and the matching backend checkout. Docker 28 or newer is recommended, because older versions let other devices in the same network reach ports on `127.0.0.1`. The examples use `https://pip.example.com`. Replace it with your own DNS name. Only the included Caddy publishes a host port. The public documentation site never needs your credentials.

## First install

If you used the [generator](https://waddleby.app/configure/), follow the generated commands with `-f compose.waddleby.yaml`. The resulting file already includes Caddy. For source overlays, create or edit a private `.env` beside `compose.yaml`. Keep its mode at 0600. Keep Caddy last so its port reset also applies to earlier overlays.

```dotenv
COMPOSE_FILE=compose.yaml:deploy/compose/caddy.yaml
WADDLEBY_HOST=pip.example.com
```

Choose [certificate handling](#https-with-caddy) first. Add [Slack](slack.md) and [Google](#google-oauth) only after preparing their app credentials. Preserve the existing project name and other overlays on upgrades.

```sh
python3 deploy/install.py
```

The installer builds the source checkout or pulls images in a verified release. Connect your [ChatGPT plan](plan.md) in the browser afterwards. For existing installations, follow the [upgrade procedure](releases.md#upgrade-and-rollback) and [diagnostics](readiness.md).

Open your HTTPS address. On an unclaimed installation find the one-time password in the chat service console with `docker compose logs chat`. It expires after 30 minutes or a restart. Keep those logs private. Choose a different password of at least 8 characters. The server saves an Argon2id verifier in the web_access volume. One sign-in opens chat and Settings. Both use the same owner password, optional passkeys and in-memory browser session. The conversation inspector shows current tasks, scheduled work, media, documents and topic memory. Main Chat’s Memory tab holds global notes. Settings holds personal details, assistant behavior and activity. Topic search opens with Command-F or Control-F. Sessions expire after 30 idle minutes, on restart or when locked. Talking in a live call counts as use, for at most an hour per call. After 30 minutes without a click or key press, everything except the call and its conversation asks for a new sign-in, and the page closes what else was open. Anyone near the microphone can still talk to the call and ask about your other chats and connected apps, so end the call before you leave the room. Approvals never work by voice.

Name the egg to start setup. Each answer adds a crack. During the hatch, two short-lived, tool-free jobs distill setup answers and apply supported preferences. The selected color comes from the settings job or a stable fallback derived from the answers. Main Chat shows progress while the assistant prepares the introduction and first-day review. Enter your own name, connect ChatGPT and describe preferences in the guided conversation. App permissions save immediately. Other replies become private profile input after confirmation. Ask in chat to schedule a brief or change a notification rule. Use Settings to change the name or bird color.

### HTTPS with Caddy

The included Caddy is the one address of an installation. It sends the paths in [routes.json](routes.json) to `chat` and everything else to `web`, the container with the web app. Without a domain it listens on `127.0.0.1:8080` only. [The HTTPS overlay](compose/caddy.yaml) adds your domain and keeps the local port, which the ChatGPT sign-in needs. Use the HTTPS hostname for the browser, passkeys, Apple pairing and OAuth. This address refuses public clients and the ChatGPT callback under `/auth/`. Keep the host firewall restricted to trusted clients. Never forward public requests through a trusted private address.

- **Port in use.** Set `WADDLEBY_PORT` for the local port or `WADDLEBY_HTTPS_PORT` for HTTPS in `.env`. The HTTPS port becomes part of your address, so register passkeys and OAuth callbacks with it. Automatic public certificates need port 443.
- **Caddy behind another proxy.** Set `WADDLEBY_TRUSTED_PROXIES` to the address or range of that proxy. Until then Caddy refuses forwarded requests, because every visitor would seem to come from the private address of the proxy. The proxy has to send `X-Forwarded-For`. `X-Real-IP` or `Forwarded` alone is refused.

- **Publicly trusted certificate.** Point DNS at the server. Caddy must be able to reach the issuer, and the issuer must reach TCP 443 for [TLS-ALPN validation](https://caddyserver.com/docs/automatic-https). Use private DNS for owner access over the LAN or VPN. If you cannot expose 443 for validation, choose the private CA.
- **Private certificate.** Set `WADDLEBY_CADDY_TLS="tls internal"` in the source deployment’s `.env`, or select **Use Caddy’s private CA** in the generator. Set up DNS on every client network. After startup copy the public root using the command below. Verify its fingerprint through a trusted channel and trust that root on the Mac, phone and other clients. Never distribute the signing key. Back up `caddy_data` securely along with the account volumes.

```sh
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt ./Waddleby-root.crt
openssl x509 -in Waddleby-root.crt -noout -fingerprint -sha256
curl --cacert ./Waddleby-root.crt -i https://pip.example.com/readyz
```

For public certificates use `curl -i https://pip.example.com/readyz`. Expect HTTP 204. For generated files use `docker compose -f compose.waddleby.yaml` and include the selected HTTPS port if different from 443. Keep `caddy_config` and `caddy_data` across restarts. Do not combine the bundled Caddy service with another listener on the same port. To listen on one address only, set `ports: !override ["192.168.1.10:443:443"]` for `caddy` in an overlay of your own after it. For the ChatGPT plan provider, use the [host-side login](plan.md#connect).

### Your own proxy

If you already run a proxy, choose one of two ways. In both, keep the original host and WebSocket upgrades, allow request bodies of 4 MB and answers that take up to 100 seconds. The containers send their own security headers, so add none and remove none.

**Keep the included Caddy.** Point your proxy at `127.0.0.1:8080` on the host, or at `caddy:8080` on the network `ingress`. Nothing else changes, also when a later release adds paths. A proxy that used `127.0.0.1:8080` before needs no change.

**Split the paths yourself.** Connect your proxy to the networks `ingress` and `pages`. Leave the included Caddy running on `127.0.0.1:8080`, because [connecting ChatGPT](plan.md#connect) only works there. Compare the paths with [routes.json](routes.json) at each update. A page titled “Your proxy needs one change” means that everything still goes to the backend.

Traefik, as an override file after the others:

```yaml
services:
  chat:
    labels:
      traefik.enable: "true"
      traefik.docker.network: ${COMPOSE_PROJECT_NAME}_ingress
      # routes.json: traefik
      traefik.http.routers.waddleby-api.rule: Host(`pip.example.com`) && (PathPrefix(`/v1/`) || PathPrefix(`/oauth/`) || PathPrefix(`/avatar/`) || Path(`/healthz`) || Path(`/readyz`))
      traefik.http.routers.waddleby-api.priority: "100"
      traefik.http.routers.waddleby-api.entrypoints: websecure
      traefik.http.routers.waddleby-api.tls: "true"
      traefik.http.services.waddleby-api.loadbalancer.server.port: "8080"
  web:
    labels:
      traefik.enable: "true"
      traefik.docker.network: ${COMPOSE_PROJECT_NAME}_pages
      traefik.http.routers.waddleby-web.rule: Host(`pip.example.com`)
      traefik.http.routers.waddleby-web.priority: "1"
      traefik.http.routers.waddleby-web.entrypoints: websecure
      traefik.http.routers.waddleby-web.tls: "true"
      traefik.http.services.waddleby-web.loadbalancer.server.port: "8080"
```

nginx, with `map $http_upgrade $connection_upgrade { default upgrade; "" ""; }` in the `http` block and this in the `server` block of your address:

```nginx
client_max_body_size 4m;
proxy_http_version 1.1;
proxy_set_header Host $http_host;
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection $connection_upgrade;
proxy_read_timeout 120s;
resolver 127.0.0.11 valid=10s;

# routes.json: nginx
location ~ ^/((v1|oauth|avatar)/|(healthz|readyz)$) {
    set $api chat:8080;
    proxy_pass http://$api;
}
location / {
    set $web web:8080;
    proxy_pass http://$web;
}
```

### First review and meeting handoffs

The first-day check uses accounts with scheduled reads. Gmail additionally requires automatic checks and Search threads. Only scheduled reads allowed on those specific account revisions are available. When an eligible Calendar or Drive account also permits polling, the welcome review can use up to five recent metadata entries from a successful check within 35 minutes, scoped to the same service, grant and permission revision. The check uses the scheduled inference budget. Empty selection queues no review. A suggestion is a Main Chat question, never authorization to write.

For a transcript tied to a Google Meet call, enable the [Meet REST API](https://console.cloud.google.com/apis/library/meet.googleapis.com) and authorize a separate Meet account. For automatic recaps, allow scheduled use of Read meet transcript and choose that account in Calendar under **After meetings**. The worker binds the read to an observed Google Meet code and the event midpoint. It requires a completed Google transcript and matching grant revisions. It never starts transcription or falls back to a title search. The fallback runs about 20 minutes after the event. A still-processing transcript gets one retry 30 minutes later. Results above the gateway limit of 48 KiB are skipped. Configure [Meet events](meet-events.md) to run sooner. An authorized Mac can separately import up to 1 MiB with both Meet tools on Always allow. Google's [artifact documentation](https://developers.google.com/workspace/meet/api/guides/artifacts) describes transcript access and the 30-day entries window.

For Drive-based recaps, enable scheduled reads for Drive search and file content. In Calendar, enable scheduled reads and polling for List events, then select the Drive account under **After meetings**. Calendar polls include a four-hour lookback for these accounts. A timed meeting seen before and after it ends can queue one check at the end plus 20 minutes. A missed scan, absent meeting metadata, or notes that arrive after the check can leave a gap. After changing Drive access, select it again in Calendar. Use **No automatic recaps** to stop. Review proposed external changes separately in web settings.

Account edits use the global owner profile in USER.md. Reply style uses an owner-approved communication note in SOUL.md. Each save checks the memory version. Private preparation jobs retain the relevant question and answer pairs until settlement. Only the settings job sees the example. It can classify writing style and named area boundaries. The introduction receives saved preferences without the original answers. A failed job never falls back to copying the answer.

## Live voice

Include `voice` in the [app selection](#deploy-connectors) and set `WADDLEBY_LIVE_VOICE_API_KEY` in the server environment. Use an OpenAI project with GPT-Live-1.2 and prompt-generated voice access. Keep the key on the server. The chat service needs outbound HTTPS and WebSocket access to api.openai.com. Allow 100 seconds for voice creation through a reverse proxy. The chat binary embeds English stock WAVs for Marin, Cedar and Coral. Playing one requires no provider connection or credits. Explicit paid previews use the Live WebSocket with silent input and return one short WAV. Calls use audio-only WebRTC.

The chat service keeps the library, selected voice, voice-only instructions and revision in the web_access volume. Back it up with the deployment. Generated IDs are specific to the OpenAI project. If you switch projects, choose a built-in voice before calling. Generation saves an adult voice using a fixed description of selected traits. Raw owner data, chat, example replies and free-form instructions are excluded from creation. The description and ID are retained on the server. New calls receive explicit voice-only instructions, the assistant name, the name the owner chose, their local time and up to eight messages or call recaps from the last two hours of the same chat, shortened to 400 characters each. Messages that start with `/private`, their answers and forgotten context stay out.

A timeout can leave a saved voice at OpenAI. Check the pending request first. Recovery matches its unique request name and exact description without repeating the POST. Dismissing the request only clears the local lookup. It does not delete a provider resource. Each generation uses a slot in the provider’s organization-wide library. See [OpenAI custom voices](https://developers.openai.com/api/docs/guides/custom-voices) for limits, retention and pricing.

## Security and devices

Change the password from **Settings → Security** with the current password. Other browser sessions and unused pairing codes expire when the password changes. Passkeys and paired devices remain valid until removed. The same page lists each passkey with where it is kept and when you added it. **Remove** ends its use for sign-in here but leaves the copy in your password manager. Passkeys added before this list existed show no date. Use a trusted HTTPS hostname for passkeys.

## Pair an Apple device

Open **Settings → Devices → Pair device**. It uses your current web session. Check the displayed HTTPS address matches your Caddy hostname and port. Create a setup code. For a reachable HTTPS origin, tap **Scan QR Code** in Waddleby on your phone or iPad. Allow camera access and point it at the server’s QR image. You can also copy the text and paste it into the app on any platform. Loopback addresses offer copy only. Check the destination before connecting. Only the most recent code works and it expires after five minutes. The server returns a distinct device key, saved to Keychain. Use **Remove** in **Settings → Devices** to disconnect it. Previously paired operator keys are separate and must be rotated on the host.

Keep the one-time password, device codes and passwords private. Protect and back up the `web_access` volume along with the other settings volumes. For password recovery, stop chat and take a secure backup. Remove the `password` verifier and `passkeys` record from that volume and restart chat. Confirm ownership again using the newly printed password. Leave the `devices` file intact to keep pairing.

Save COMPOSE_FILE in your private environment so subsequent commands select the same services. To keep the [ChatGPT registration](plan.md) in a host directory, add its overlay before Caddy.

## Deploy connectors

The gateway runs as a private service. Keep the public callback URLs pointing to the API. For a manual installation, select all the apps you want together. For example, to enable Google and Slack, run

```sh
python3 deploy/prepare.py --apps google slack
```

This writes one `private/apps.json` with the selected mounts and environment references. Connector settings go to `gateway`. Push and voice stay with `chat`. Credentials stay in their original files or environment variables. Running setup again without `--apps` keeps the selection. Supplying `--apps` replaces the list, so include every app you want to keep. To disable all apps, remove `private/apps.json` from `COMPOSE_FILE`. Existing account volumes stay on disk.

Add `private/apps.json` once after the base file in your private `.env`. Keep other overlays and place Caddy last. For this example, set the Slack credentials alongside the following values.

```dotenv
COMPOSE_FILE=compose.yaml:private/apps.json:deploy/compose/caddy.yaml
WADDLEBY_HOST=pip.example.com
```

| App | Account setup |
| --- | --- |
| `google` | Web client JSON on the host, Google sign-in per account |
| `discord` | [Discord](#discord) · Unofficial personal sessions and live notifications |
| `github` | Personal access token for GitHub’s official remote MCP endpoint. Automatic checks and webhooks need a classic token with the `notifications` or `repo` scope, because GitHub’s notifications API rejects fine-grained tokens |
| `slack` | [Slack](slack.md) with browser OAuth and optional Socket Mode |
| `linear` | Linear API key for each workspace |
| `notion` | Browser OAuth with dynamic registration on the settings origin |
| `homeassistant` | Home Assistant address and long-lived token. Then [choose which devices to share](homeassistant.md) |
| `t3code` | [T3 Code](t3code.md) address, then a read-only sign-in in the browser |
| `meet-events` | [Google Meet events](meet-events.md) also require `google` |
| `push` | [Apple push notifications](connectors.md#enable-approval-notifications) |
| `voice` | Live voice calls using a dedicated project key |

### Discord

**Account risk.** Discord [prohibits personal account automation](https://support.discord.com/hc/en-us/articles/115002192352-Automated-User-Accounts-Self-Bots) and may terminate accounts. QR sign-in grants a full session. Only enable this connector on a host the owner controls.

- **Generated installation.** Choose Discord under Tools and regenerate the complete bundle. The generated Compose file already includes the switch and volume. Keep the same Compose project name when updating.
- **Source installation.** Include `discord` in the [app selection](#deploy-connectors). Follow [first install](#first-install) or, on an existing server, run `docker compose config --quiet` and `docker compose up -d --build --wait gateway`.
- **Kubernetes.** Set `connectors.discord: true` with `network.gatewayHTTPS: true` in the Helm values.
- **Verification.** Only `gateway` should have `WADDLEBY_CONNECTIONS_DISCORD=true` and mount `accounts_discord` at `/var/lib/waddleby/settings/discord`. Discord needs outbound HTTPS and WebSocket access. There’s no extra container, public callback, bot token or application ID. The switch makes Discord available in Settings. It does not sign in an account.
- **Storage and removal.** Protect this volume and backups as credentials. They can contain full personal sessions. Sign out each profile before removing Discord from the list. Removing a mount does not erase the volume or invalidate a Discord session. Review active devices in Discord if access is in doubt.

### Google Contacts and identity links

[Google People API](https://console.cloud.google.com/apis/library/people.googleapis.com) access is read-only. Link each address book separately. Searching saved contacts, Other Contacts and the Workspace directory are separate tools. Other Contacts and directory access require their own opt-ins. The owner can confirm a specific address or identifier under **Google Contacts → People and links**. Only the web settings session may make or undo those links. The chat gateway returns matching labels during permitted interactive reads. It never grants a write or alters notification priority.

Recent identifiers and search results are held in bounded process memory and eligible for review for 30 minutes. Confirmed links are stored in the private `web_mcp` volume as `people` beside account permissions. Back up that volume with the account settings. Disconnecting or replacing a grant invalidates its links.

### Google Tasks

Enable the [Tasks API](https://console.cloud.google.com/apis/library/tasks.googleapis.com) in the same project. Register `https://www.googleapis.com/auth/tasks.readonly` for read-only connections and `https://www.googleapis.com/auth/tasks` for optional changes. Reuse the Google web client and callback. Connect each account separately. The [task list API](https://developers.google.com/workspace/tasks/reference/rest/v1/tasks/list) is paginated. Automatic checks read titles, dates, status and identifiers on the default list. A full successful scan replaces the previous snapshot. A [due date](https://developers.google.com/workspace/tasks/reference/rest/v1/tasks) has no time of day. Reading notes and making each change require separate review by default. Closing and reopening supply the reviewed etag with If-Match.

### Google editors

Enable the [Docs](https://console.cloud.google.com/apis/library/docs.googleapis.com), [Sheets](https://console.cloud.google.com/apis/library/sheets.googleapis.com) and [Slides](https://console.cloud.google.com/apis/library/slides.googleapis.com) APIs. Reuse the existing Web client and callback. In Google Auth Platform → Data Access, add the following scopes for read-only accounts.

```text
https://www.googleapis.com/auth/documents.readonly
https://www.googleapis.com/auth/spreadsheets.readonly
https://www.googleapis.com/auth/presentations.readonly
```

For each service that needs editing, add its scope without `.readonly`, then enable changes and sign in again for that connector. Write grants are broad within the corresponding editor. Server-side per-account tool permissions still apply. Authorized editor tools default to Ask, including reads. Without an editing grant, writes stay blocked. Copy the file ID from its URL or use a separately authorized Drive lookup.

[Docs](https://developers.google.com/workspace/docs/api/reference/rest/v1/documents/batchUpdate) and [Slides](https://developers.google.com/workspace/slides/api/reference/rest/v1/presentations/batchUpdate) use requiredRevisionId. A replacement affects every exact match. The card shows the text pair and target. Open the original to check the surrounding text. Creation and initial content are two provider requests. If the second fails, check for a blank file before retrying.

[Sheets](https://developers.google.com/workspace/sheets/api/reference/rest/v4/spreadsheets.values/update) accepts a rectangular A1 range on one named tab, up to 100 cells. The gateway rereads formula values, rejects changed inputs and writes with RAW. Formula cells and formula inputs are unsupported. This read-check-write sequence has no atomic revision precondition. Avoid concurrent editing of the selected cells.

### Google OAuth

**Choose the kind of app first.** An app in [Personal mode](https://support.google.com/cloud/answer/15549945) needs no verification and has no seven-day limit, but lets in only the account that created it. Create one for each account, or a single External app and choose **Publish app** under Audience. External in Testing ends every sign-in after seven days. Google can't convert a Personal app into another kind, or the other way round. The [website](https://waddleby.app/docs/google/) has the steps for both.

**Several apps.** Put the downloaded files one after another into `private/google_oauth.json`, such as `cat private.json work.json > private/google_oauth.json`. A JSON list works too, up to 16. Then every Google form has the choice **Google app**, with the IDs of the Google Cloud projects. Each account keeps the app it signed in with. If you remove that app from the file, its accounts ask for a new sign-in. Edit the account to choose another one. Gmail and Meet events only reach accounts whose app is in the project of the Pub/Sub topic. The others keep their regular checks.

1. Select the OAuth project and enable the APIs you use. For all nine, run `gcloud services enable gmail.googleapis.com calendar-json.googleapis.com drive.googleapis.com meet.googleapis.com people.googleapis.com tasks.googleapis.com docs.googleapis.com sheets.googleapis.com slides.googleapis.com` in Cloud Shell. Google MCP services and the AI agent option are unnecessary.
2. For an External app, complete Google Auth Platform branding and contact information and publish it. Workspace administrator policy still applies. Under Data Access, use the prefix `https://www.googleapis.com/auth/` for each selected scope. Gmail starts with `gmail.readonly`, uses `gmail.modify` for mail management, and optionally adds `gmail.settings.basic` for filters. Calendar requests `calendar.calendarlist.readonly`, `calendar.events.freebusy` and either `calendar.events.readonly` or `calendar.events`. Google Tasks requests `tasks.readonly` or `tasks` for changes. Google Contacts requests `contacts.readonly`, with optional `contacts.other.readonly` and `directory.readonly` for those individual searches. The optional Meet connector uses `meetings.space.readonly` with its own sign-in and account permissions. Drive requests `drive.readonly` plus optional `drive.file` for files available to this app.
3. Create a **Web application** client. In **Authorized redirect URIs** enter `https://pip.example.com/oauth/google/callback` with your real hostname and any nonstandard port. Use a domain you control with a public suffix, even when using private DNS. IP addresses and local-only suffixes can fail [Google’s validation](https://developers.google.com/identity/protocols/oauth2/web-server#uri-validation). Download the updated Web client JSON into `private/google_oauth.json`. Keep the parent directory mode 0700 and set the file to 0444 for the unprivileged container. Keep it out of logs and version control.
4. The server uses that callback below its own address, which the Caddy overlay takes from `WADDLEBY_HOST`. With another proxy set `WADDLEBY_WEB_ORIGIN`, such as `https://pip.example.com`. Without either it is `http://127.0.0.1:8080`. Include `google` in the [app selection](#deploy-connectors). Validate with `docker compose config --quiet`, then `docker compose up -d --build --wait`.
5. Open settings from the registered origin. Choose **Connectors → Add → Connect account** and select Gmail, Google Calendar, Google Contacts, Google Tasks, Google Docs, Google Sheets, Google Slides, Google Meet or Google Drive. Enter a label and sign in. Allow offline access. Refresh the original tab. Repeat with a different label for each additional account. Check permissions after reconnecting.

Each downloaded file must contain a `web` entry and the exact callback in `redirect_uris`. After editing the callback in Google Cloud, download a new export and recreate the gateway. Each grant is stored in `accounts_google`. For the generated stack, select Google Workspace, prepare `private/google_oauth.json` and run the generated script. It supplies the redirect automatically. Never paste the export into the generator.

Check one read per service in chat. List Gmail labels, ask for tomorrow’s Calendar events and list recent Drive files. To disconnect, remove the account in web Settings. To revoke the grant with Google, review [third-party connections](https://myaccount.google.com/connections). Revoking shared access can affect other linked services.

A missing Google connector usually means the Google overlay or the Web client export is missing. A 403 can indicate a disabled API, missing OAuth scope or Workspace policy restriction. Check the link in **Google Cloud setup** for the client’s project before granting additional access.

### Permissions and polling

The gateway groups approval receipts by the originating turn. The worker queues a follow-up after each decision and reports every outcome once. What still waits does not hold back the rest. A group with a declined, failed or expired request cannot start another change. Successful groups can continue on the same grants with fresh approval for every write. Chains stop after three returns. Pending arguments and version checks are held in the private gateway_receipts table until the decision or the [deadline](connectors.md#how-long-an-approval-waits), at most 24 hours. If a request expires or changes, its arguments stay for another day, so that the owner can ask again. The original expiry survives a restart. Protect database backups like the connected accounts. PostgreSQL reserves every selected decision in one transaction before dispatch. Only an outcome and short receipt remain in the table after reservation. A restart turns an interrupted dispatch into an unconfirmed outcome. Full provider results are process-local. A Discord request survives a reconnect of the same user with the same settings. Check the provider before retrying an uncertain change.

Open **Connectors** and select an account. Gmail, Calendar, Meet, Contacts, Tasks, Docs, Sheets, Slides and Drive each have a built-in list of API tools. New accounts allow metadata searches and listings. Reading bodies and changing data require approval. Trash, spam, filters that change future mail, file sharing and event deletion start blocked. Choose **Grant additional Google permissions** to unlock more actions and check permissions after reconnecting. Discovery and refresh apply only to remote MCP servers.

Gateway writes require a one-use review with a [deadline](connectors.md#how-long-an-approval-waits). The same decision is available in web Settings, the conversation and For You on the web and paired Apple apps. Verify the exact account and arguments. The follow-up appears in the originating conversation. Opening a push only navigates to the group. Each device receives at most one accepted alert per originating turn. Never repeat an uncertain action without checking the provider. The gateway supports plain-text email with one recipient, timed calendar events and bounded text documents. It does not automatically forward email or download arbitrary binary files.

Scheduled tasks require explicit account opt-in and can only call allowed reads. In the service’s permissions, allow the polling tool and choose **Check for changes automatically**. This is independent of notification delivery. To speed up checks temporarily, select **Check every minute for one hour**. Uncheck it to return to adaptive timing early. Refresh settings to see each service’s last successful check, estimated next check and retry status.

- During work hours, active work sources check every three minutes. Other sources start at five minutes and Calendar at ten. A work source outside working hours or any source after three unchanged checks uses fifteen minutes. Server quiet hours use thirty minutes. An explicit one-hour override takes precedence over these intervals. Disabling polling stops future checks.
- The worker samples local deadlines about every fifteen seconds. GitHub and Linear use overlapping time windows and Calendar follows a rolling 48-hour window. Home Assistant sends live changes instead of being polled. A baseline is silent. Subsequent pages use the same window. The worker saves progress after three pages and continues a minute later. Invalid data, more than 100 pages or more than 1,000 items fail the check without advancing the completed window. Retries back off from one minute to one hour and honor longer provider retry requests.
- Calendar requires `list_events` for automatic reads and uses the Calendar API for the primary calendar with the same grant, Drive samples the 20 most recently modified files with `list_recent_files` without content snippets, GitHub uses `list_notifications` and Linear uses `ListIssues` for issues assigned to the key’s owner. Notion accepts signed changes when configured below. It has no automatic inbox poll. Polling can miss older changes to filtered or archived mail, and cancelled meetings. Missing items never prove deletion. Historical observations remain in workspace history after blocking.

### Starting permissions for work apps

The gateway loads GitHub, Linear and Notion tools when the owner connects an account. [The catalog](../gateway/work_apps.go) lists the ones this version recognizes. Common reads start as Always allow, reads that can expose source code, transcripts or other apps start as Always ask, and everyday changes start as Always ask. Deletions, merges, bulk changes and unrecognized tools start blocked. Background access always starts off.

A refresh keeps the owner’s choice for recognized names even when the provider rewords a description. A changed tool outside the catalog returns to blocked, and a tool added after setup starts blocked. After the owner replaces a credential, the starting permissions apply again except where the saved choice was stricter.

An allowed read from the catalog keeps working after the provider changes its definition, because the model sees only the saved one. A tool that makes changes runs only if its definition still matches the one the owner reviewed.

GitHub leaves notifications out of its default tools, so the gateway requests that toolset by header. When a provider renames a tool, update the catalog, the poll tool and the matching name in the web client together.

### Gmail monitoring

Keep **Search threads** set to **Always allow**, allow scheduled reads and enable automatic checks for each Gmail account. The worker requests a check through the gateway, which uses the existing Google grant (`gmail.readonly` or `gmail.modify`) through the gateway. No Pub/Sub or new OAuth setup is needed. The Gmail REST API must be enabled. The first setup review may read up to ten inbox sender and subject headers from the preceding 48 hours for accounts with these three settings. This does not move the polling checkpoint.

The first check saves the mailbox history ID silently. Later checks read [Gmail history](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.history/list) for inbox additions and fetch only identifiers, labels and the From and Subject headers. Messages removed from the inbox before inspection are skipped. A page of messages and its checkpoint commit together. The worker reads up to three batches of ten per pass and resumes unfinished work a minute later. A failed read keeps the previous checkpoint. If Google expires it, the gateway captures a new baseline and rescans the inbox since the previous completed window with two minutes of overlap. Message IDs prevent repeat alerts. A provider outage, delayed indexing during recovery, or archiving before the check can still leave gaps.

## Skills

Open **Skills**. The chat service and agent share the same read-only skills directory. Server guides override bundled guides by name. After editing a trusted procedure, refresh the page. If loading fails, check the [server guide format](agents.md#skills). The agent and settings both fall back to bundled procedures.

Review personal skills in their original conversation or in web settings. Enabling a proposed skill requires reviewing its text. Edits, feedback, pauses and deletion use the same revisions as the Apple clients.

## Tools, keys and backup

- Add an HTTPS MCP endpoint with a unique lowercase server name and an explicit list of trusted read tools. A token is optional. You can add up to eight servers. Discover tools and grant access in web settings. Treat a custom server’s read-only declarations as a trust decision.
- Set `WADDLEBY_LIVE_VOICE_API_KEY` for the `voice` app and `WADDLEBY_DECISIONS_API_KEY` for `deploy/compose/triage.yaml` in the private Compose environment. Remove the old shared-key and web-key overlays. Rotate by recreating the affected service. Keep the environment file mode 0600. Use `docker compose config --quiet` because expanded configuration and Docker inspection can reveal keys. Web settings manage connector accounts and permissions. Models, service keys and deployment switches remain on the host.
- The enrollment password, deployment secrets and OAuth client configuration live under operator control. The selected identity and instructions use the same versioned workspace records as Apple. Managed credentials are stored as private files in named volumes, without application-level encryption. Each connector mounts its own volume. The agent mounts no MCP credential volume. Triage receives only the key of its screening provider. The settings service has access to all enabled configuration volumes.
- Protect host and Docker access. Back up `caddy_data`, `caddy_config`, the `accounts_*` and `web_*` volumes with the private directory and the [workspace backup](README.md) using encrypted storage. Stop configuration changes while backing up. Restore with the same project, volume names and ownership. Do not use `docker compose down -v` on an installation you want to keep.

## What Pip learns

**Settings → What Pip has linked** lists the area of every account Pip checks, today’s kind of day, corrected senders, delivery rules, topic links and grouped updates. Each entry says whether you or Pip decided it, and you can change or remove it there. An account without a scheduled check is not listed.

Choose an area for an account under **Used for**, or add a new one there. A GitHub account can also list repositories that differ from the rest, such as `lake/ferry`, or all repositories of an owner as `lake/*`. The exact repository wins over the owner, and both win over the account. A correction of a single notification and the area of a linked topic still take priority.

There is no area field at sign-in. When learning is enabled, Pip can infer an account area from at least two distinct confirmed project links or alert corrections that all agree. Conflicting signals leave it unclassified. In Main Chat say “My Gmail account Office belongs to work” or “Keep Office Gmail unclassified.” An unclassified account gets an area only from a correction or a linked topic, never from a guess. Ask to resume automatic classification to remove the override. Use the exact account label and service. Corrections for individual notifications still take priority. Reconnecting with a new grant starts fresh.

With learning enabled, Pip checks once after startup and then every 30 minutes. It looks at activity times in confirmed work conversations over four weeks, then busy times on work calendars over the next 30 days. It requires four days with usable observation windows, and at least two occurrences of a weekday to include it. It rounds the typical observed range out to the hour. This is an estimate. The fallback is the server’s configured window.

- Morning and wrap-up routines follow the learned window. An explicit change to an individual routine’s time or days detaches that routine. A paused routine stays paused.
- When a meeting routine is active, three work meetings with four or more guests can move its initial lead from 15 minutes to 30. Ask for a specific lead between one and 120 minutes to override this.
- Priority senders need positive activity on at least three days in 30 days, from helpful feedback or approved email deliveries. Incoming volume alone never qualifies. Priority adds review, without bypassing quiet hours or granting send access.

Use **What I learned** to review the evidence and undo an inference. Undo restores the previous preference and protects it against relearning. Main Chat can accept direct corrections, for example “I actually work Monday to Thursday, 08:30 to 16:30”, “Give me meeting briefs 20 minutes ahead” or “Stop prioritizing jo@example.org”.

Choose **Your day → Morning brief → Preview in Main Chat** for a current snapshot. A preview does not spend a model call, consume queued notices, move the next delivery or send a push. The Apple app offers preparation actions beside relevant rows. Each places a request in the correct chat for editing. Separate consent is required before any external action.


### Today only

Ask in Main Chat, “What kind of day do you think I’m having?” Correct a mistaken estimate with “I’m actually working today” or “Treat today as a vacation day.” You can also specify a busy day, travel or a day off. Say “Go back to automatic for today” to undo the correction. It expires at midnight in the workspace time zone. Your regular hours, permissions and calendar stay unchanged.

## Private memory review

Migration 114 adds an optional file key for a shorter version of a memory, a per-conversation review timestamp, and an attention revision for setup. Include the content volume with database backups. Keep the current agent and chat service on the same version.

The private worker runs memory condensation and Dreamer on the existing Owl model profile. Neither job receives connectors, web search or notebook tools. Both use background quota. Pausing background work or choosing Quiet suspends them. Dreamer requires adaptive learning. The 48-hour idle review takes up to ten unreviewed Main Chat statements plus up to four eligible topic statements, prioritizing agent hints and then recently consulted topics. Archive reviews split the full visible text conversation into bounded requests and can cost more on long topics. Dreamer retains references and offsets and rechecks source eligibility before saving. Suggestions expire after three months unless confirmed. Memory condensation keeps the source revision intact and skips structured profile settings and writing examples.

### Optional signed webhooks

Migration 116 persists delivery fingerprints for seven days and coalesces wake-ups per account. Automatic checks still use the permission gateway, quiet baseline and provider backoff. GitHub repository changes and Linear issue or comment changes trigger an earlier check of the authorized feed on a worker tick. They cannot expand the feed. Notion has no inbox poll. Its signed change notices enter normal triage with the event type, timestamp and entity ID only. See [events](events.md) for each service. Turning on a Linear webhook creates it when the key has admin permission.

Use a public HTTPS reverse proxy that allows only POST requests to the exact callback paths you enabled. Use a separate hostname in the Caddyfile and forward only those paths to chat on the ingress network. Keep the LAN and owner routes private. Preserve raw JSON and signature headers, disable request body logging, rate-limit deliveries and cap bodies at 2 MiB. For example, on the Docker host, replace the placeholder with a path copied from Settings.

```caddyfile
hooks.example.com {
    @configured {
        method POST
        path /v1/hooks/ACCOUNT_ID/CALLBACK_KEY
    }
    handle @configured {
        reverse_proxy chat:8080
    }
    respond 404
}
```

Use a different signing key per account. GitHub uses X-Hub-Signature-256, Linear uses Linear-Signature and a signed millisecond timestamp within one minute, and Notion uses X-Notion-Signature. Monitor clock synchronization. An unsigned Notion challenge expires after ten minutes and never enables delivery by itself. Delivery attempts during a provider outage may need manual redelivery. Disable a webhook and save before rotating its callback path. No public listener or provider subscription is created by Compose.
