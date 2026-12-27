# Events

With automatic checks on, Pip reads a service every few minutes, and every 30 minutes during quiet hours. An event tells Pip about a change right away. Events never add access. They either start a check you already allowed or deliver what the service sent to your account. Regular checks stay on wherever they exist, because every service can lose an event.

| Connector | How a change arrives | Setup |
| --- | --- | --- |
| Slack | Outbound connection | [Socket Mode](slack.md) |
| Discord | Outbound connection | Turn on events for the linked account |
| Home Assistant | Outbound connection | [Share devices](homeassistant.md) |
| GitHub | One small request per minute | None with a classic token. [Details](#github) |
| Linear | Webhook | [Turn on the webhook](#linear) |
| Notion | Webhook | [Create a subscription in Notion](#notion) |
| T3 Code | One small request every 30 seconds | [Share projects](t3code.md) |
| Gmail | Google Pub/Sub | [Topic and permission](#gmail) |
| Google Calendar, Drive | Call from Google | [A public callback address](#calendar-and-drive) |
| Google Meet | Google Pub/Sub, finished transcripts | [Event-driven recaps](meet-events.md) |
| Google Tasks | Not offered by Google | Regular checks only |
| Google Contacts, custom MCP servers | Not offered | Read only when needed |
| SBB, weather, maps, holidays | Not offered | Regular checks only |

Docs, Sheets and Slides report changes through Drive. Several changes in a row become one check: at most every 10 seconds, and every two minutes for Drive, which announces every save.

## Public callback address

Linear, Notion, Calendar and Drive call `/v1/hooks/ACCOUNT/KEY` on your server. The other services need no inbound access. If the whole web client is already public, nothing else is required. Otherwise publish only this path, with a certificate from a public authority. Google replaces its key about once a week, so allow the whole prefix.

```caddyfile
hooks.example.com {
    @events {
        method POST
        path /v1/hooks/*
    }
    handle @events {
        reverse_proxy chat:8080
    }
    respond 404
}
```

The automatic setups use the host of your Google redirect URI, or of the Slack one without Google. That host has to be the public one. For a separate hooks host, register Linear and Notion by hand and keep regular checks for Calendar and Drive.

Every key is random. Linear and Notion also sign each call. Google sends the channel and token of the current registration. Anything else gets a 404 or 403.

## GitHub

GitHub has no push for personal notifications. It offers a [conditional request](https://docs.github.com/en/rest/activity/notifications) made for frequent checks, which does not count against the rate limit while nothing changed. The gateway sends one per minute, or less often if GitHub asks, and starts the regular check when there is something new.

1. Connect GitHub with a **classic** token that has the `notifications` scope. Fine-grained tokens cannot read notifications.
2. Allow **List notifications**, turn on scheduled reads and automatic checks, and save.

A repository webhook is optional and can start the check a little sooner. It needs admin rights on the repository and only covers that repository. Turn on **Webhook**, save, and add the callback under **Settings → Webhooks** in the repository with content type `application/json` and a shared secret of at least 16 characters.

## Linear

Linear discourages frequent requests and offers webhooks. Only a workspace admin can create one.

1. Allow **List issues**, turn on scheduled reads and automatic checks.
2. Turn on **Webhook** and save.

What happens next depends on the API key.

- **The key has admin permission.** The gateway creates a webhook named “Waddleby” for issues and comments in all public teams, stores its secret and shows **Enabled** within a minute. Turning the switch off deletes it.
- **The key is limited to reading.** This is the safer key. Linear refuses, and the gateway tries again once a day. Ask an admin to open **Settings → Administration → API**, create a webhook with the callback URL for **Issues** and **Comments**, and give you its signing secret. Paste it next to the switch and save.

A webhook for a private team has to be created by hand. Linear signs the time of each call, so the server's clock must be right.

## Notion

Notion has no regular check, so without a webhook Pip only reads it when asked. Notion lets you create the subscription only in its own settings.

1. Set **Notion fetch** to **Always allow**, turn on scheduled reads and **Webhook**, and save. Copy the callback URL.
2. In [Notion's connections](https://app.notion.com/developers/connections), create a connection for the same workspace. Under **Webhooks** choose **Create a subscription**, enter the URL and pick page, data source or comment events.
3. In Waddleby choose **Get verification token**. In Notion choose **Verify** and paste it. Save in Waddleby within ten minutes.
4. Add the connection to every page or database you want to follow, in the page's ••• menu.

A notice says which page changed, not what changed.

## Gmail

Gmail uses the same Pub/Sub topic, subscription and key as Meet. [Create them](meet-events.md#prepare-google-cloud) in the project that owns your OAuth client, then let Gmail publish.

```sh
gcloud pubsub topics add-iam-policy-binding waddleby-meet \
  --member=serviceAccount:gmail-api-push@system.gserviceaccount.com \
  --role=roles/pubsub.publisher
```

Configure the topic, subscription and key as described for [Compose](meet-events.md#configure-the-server). With Helm, set `connectors.meetTopic` and `connectors.meetSubscription` and add the key as `google_pubsub` to the Secret. The settings keep their Meet names. You can leave recaps off.

Every Gmail account with automatic checks registers itself. If your organization restricts sharing by domain, an administrator has to allow Gmail's service account. Google sends the mailbox address and a history number, never message content.

## Calendar and Drive

These need no switch. An account with automatic checks registers itself when the server has an HTTPS redirect URI. Calendar covers the primary calendar. Drive covers every file the account can see.

Google confirms the address with a first call. If none arrives within two minutes, the gateway ends the registration and tries again after an hour, then less often. A server that is only reachable at home keeps its regular checks.

## Check that it works

The settings API reports `events` for GitHub, Gmail, Calendar and Drive as `live`, `pending` or `unavailable`. Linear and Notion show **Enabled** next to their webhook. To test, make a change in the service and watch the time of the last check in **Settings → Connectors**. For GitHub, ask someone to mention you, because your own actions do not notify you. The metric `waddleby_operations_total{operation="webhook"}` counts events from webhooks, Google and GitHub.

| Gateway log | What to do |
| --- | --- |
| `callback address not reachable from the internet` | Publish `/v1/hooks/*` with a public certificate, or keep regular checks |
| `registration refused; check the topic permission, API and sign-in` | Check the publish permission, that the topic is in the OAuth client's project, and the account's sign-in |
| `check that the token is classic and has the notifications scope` | Replace the GitHub token |
| `Linear refused to create the webhook` | Create it by hand, or use an admin's key |

After fixing a Google setup, restart the gateway to try again right away.

## Turn events off

Turn off automatic checks for GitHub, Gmail, Calendar or Drive, or the webhook for Linear and Notion. The server stops accepting events at once. Delete a webhook you created by hand at the service too. When you remove an account, Google's registration ends within a week by itself. For Linear turn the webhook off first, because the removed key can no longer delete it.
