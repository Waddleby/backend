# Slack connector

Waddleby uses the [Slack Web API](https://docs.slack.dev/apis/web-api/) through the Beeper Go client and its own permission gateway. Live notices use [Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/). Install one app in the workspace you want to link. Workspace approval rules apply. No Slack-hosted MCP service or public incoming webhook is needed.

## 1. Create the Slack app

Use the [Caddy HTTPS address](web.md#https-with-caddy) of your own installation throughout. Replace the example hostname everywhere. Have a workspace admin approve installation if required. Each user authorizes access as themselves.

1. In the public setup generator choose **Tools → Slack**. Extract `slack-manifest.json` from the setup ZIP. For an existing source deployment, generate it from the backend directory instead.

   ```sh
   python3 deploy/slack-manifest.py --origin https://pip.example.com > slack-manifest.json
   ```

2. Open [Your Apps](https://api.slack.com/apps), choose **Create New App → From a manifest**, select the intended workspace, paste the JSON and review it before creating the app.
3. Under **OAuth & Permissions**, verify the redirect URL is exactly `https://pip.example.com/oauth/slack/callback`. Include the external port for a nonstandard HTTPS port. The [template](../console/slack-manifest.json) contains an example hostname. Import the generated copy for your server. It requests user permissions for conversation listing and history, profiles, reactions and sending. It requests no bot or workspace search permissions. Leave token rotation off for this version.
4. Under **Basic Information → App Credentials**, copy **Client ID** and **Client Secret** to the host’s private Compose environment. The App ID, signing secret and user token serve different purposes.
5. Optional live events need [Socket Mode](https://docs.slack.dev/apis/events-api/using-socket-mode/). The manifest enables it and subscribes to user events for messages and reactions. Under **Basic Information → App-Level Tokens**, generate a token with only `connections:write`. Store that `xapp-` value in `WADDLEBY_SLACK_APP_TOKEN`. Skip this step for on-demand tools only.

## 2. Configure Compose

Keep one app per installation. In the backend directory, edit the existing `.env` in place, restrict it to the operator with `chmod 600 .env`, and keep it out of version control. Replace the placeholders locally. Never paste secrets into the generator, a manifest or a chat.

```dotenv
WADDLEBY_SLACK_CLIENT_ID=replace-with-client-id
WADDLEBY_SLACK_CLIENT_SECRET=replace-with-client-secret
# Optional live events
# WADDLEBY_SLACK_APP_TOKEN=xapp-replace-with-app-level-token
```

**Generated setup.** The generated Compose file already includes Caddy, the selected port, the callback and a private account volume. Follow its setup instructions. For an existing generated stack, regenerate with all previous selections, then use `docker compose -f compose.waddleby.yaml config --quiet` and `docker compose -f compose.waddleby.yaml up -d --build --wait`.

**Source overlays.** Include `slack` in the [app selection](web.md#deploy-connectors). On a fresh Slack-only installation run `python3 deploy/prepare.py --apps slack` and set these values in `.env`.

```dotenv
COMPOSE_FILE=compose.yaml:private/apps.json:deploy/compose/caddy.yaml
WADDLEBY_HOST=pip.example.com
```

The callback follows from the hostname. With a proxy other than Caddy set `WADDLEBY_WEB_ORIGIN` to your HTTPS address. Follow [first install](web.md#first-install) for a new server. For an existing installation, run `docker compose config --quiet` and `docker compose up -d --build --wait`. Recreate the gateway after rotating a credential. Only the gateway receives the Slack credentials.

## 3. Authorize and test

1. Open the registered HTTPS origin. In **Settings → Connectors**, select Slack, enter a label and choose **Continue to sign in → Sign in with Slack**. On Apple devices the Apps sign-in link opens the same browser form. Choose your workspace, review Slack’s consent prompt, then return to the original tab and choose **Refresh connections**. Repeat for another authorized user with a different label.
2. The server checks the user and workspace with Slack’s `auth.test` before saving the grant in `accounts_slack`. Ask “List my joined Slack channels on Work” using your account label. Five reads are ready immediately. Sending or replying as you requires one approval for the exact conversation and text. Review or block individual tools under **Permissions**.
3. For live notices, enable **Receive DMs, mentions, thread replies and reactions** when linking. This opts into background reads. Check scheduled access and the channel and thread read rules after changing settings. Have a colleague send a fresh DM to test. Pip may defer or batch it according to your notification rules. Socket Mode reconnects with backoff and has no history backfill.

## Troubleshooting and removal

- **Slack is absent.** Check the selected Compose files and both client settings. If only the event toggle is missing, supply the app-level token and recreate the gateway.
- **Sign-in failed.** Check workspace approval, the exact callback, scopes and client credentials. Use the same browser for the whole flow. Restart a cancelled or expired attempt from Settings. Reconnect the same workspace and user, or add a different account separately.
- **No events.** Check the app token belongs to this app, Socket Mode is enabled, user events are subscribed and outbound HTTPS and WebSocket connections are allowed. Reinstall after scope changes. No inbound Slack webhook is required.
- **Disconnect.** Use **Manage account → Disconnect** and revoke the app’s grant in Slack to end provider access. Previously delivered observations stay in Waddleby.

## Data handling

Slack sends message payloads from authorized conversations to the gateway. It filters out your own messages, edits, unrelated channel traffic and unmatched grants. A bot message only passes if it mentions you by name. Direct messages, group DMs, explicit mentions and visible thread replies carry up to 2 KiB of message text into the event pipeline. That includes the text and author of a forwarded message, which can come from a conversation you are not in. A mention inside the forwarded text does not count as a mention of you.

For a message that mentions you, a direct message or a reply in a thread you follow, Waddleby also reads what was said before it: the start of the thread and up to four messages from the last 24 hours, or up to four earlier messages in the channel. The assistant needs them to see what a short request is about. They are stored with the waiting event and deleted once it is assessed. The optional triage model does not get them. If Slack is slow or refuses, the message arrives without them.

 Message reactions include the emoji, actor, channel and target timestamp. If both channel and thread reads are allowed for automation, Waddleby uses the linked user’s [reactions.get](https://docs.slack.dev/reference/methods/reactions.get/) to identify the exact message. For a threaded message it uses [conversations.replies](https://docs.slack.dev/reference/methods/conversations.replies/) to attach a bounded excerpt of the parent and first replies alongside the reacted-to text. The context is limited to 2 KiB. During bursts, rate limits or slow reads the reaction can arrive with partial or no thread context. No file bytes are imported. A reply counts as yours if you started, follow or wrote in its thread. A reply or reaction between other people is dropped before any model reads it, unless a notification rule, preference, watch, commitment or linked project or person matches. If Slack does not say who follows a thread, the assistant decides. Waddleby resolves sender and channel names when **Read user profile** and **List channels** are allowed for automation, and asks `auth.test` for the workspace address so a brief can link to the message. These observations can reach the configured triage and assistant models. Check the organization’s data policy before connecting. To revoke the underlying grant, remove the authorization in Slack as well.
