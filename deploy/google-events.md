# Google events

With automatic checks on, Pip normally reads Gmail, Calendar and Drive every few minutes, and every 30 minutes during quiet hours. Google can announce a change instead, so the same check runs within seconds at any hour. The regular checks stay on, because Google may delay or drop an announcement.

| Product | How Google announces a change | What you need |
| --- | --- | --- |
| Gmail | Pub/Sub, for changes in the inbox | The [Pub/Sub topic and subscription](meet-events.md#prepare-google-cloud) used for Meet, plus the permission below |
| Calendar | HTTPS call, for the primary calendar | A callback address Google can reach |
| Drive, including Docs, Sheets and Slides | HTTPS call, for any file the account can see | A callback address Google can reach |
| Meet | Pub/Sub, for finished transcripts | [Event-driven recaps](meet-events.md) |
| Tasks, Contacts | Not offered by Google | Tasks keep the regular checks. Contacts have none. |

There is no switch. An account is registered while its automatic checks are on and removed when you turn them off. Registrations last about a week and renew themselves, Gmail daily. They use the read permission you already granted.

## Gmail

Use the topic from the project that owns your OAuth client, and let Gmail publish to it.

```sh
gcloud pubsub topics add-iam-policy-binding waddleby-meet \
  --member=serviceAccount:gmail-api-push@system.gserviceaccount.com \
  --role=roles/pubsub.publisher
```

If your organization restricts sharing by domain, an administrator has to allow this account. Restart the gateway afterwards, or wait for the next attempt. The settings keep their `MEET_EVENTS` names. Without Meet, configure them the same way and leave the recap option off.

Google sends the mailbox address and a history number. Pip never puts message content in Pub/Sub.

## Calendar and Drive

Google calls `/v1/hooks/ACCOUNT/KEY` on the host of your Google redirect URI. Only that path needs to be public. See the [webhook proxy example](web.md#optional-signed-webhooks). The path contains a random key that changes with every registration, so allow `/v1/hooks/*` instead of one exact path. The host needs a certificate from a public authority.

Google confirms a new address with a first call. If none arrives within two minutes, the gateway logs `callback address not reachable from the internet`, ends the registration and tries again after an hour, then less often. A server that is only reachable at home simply keeps its regular checks.

Each call must carry the channel and token of the current registration. It has no content, and Pip uses it only to start the check you already allowed. Several changes become one check: at most every 10 seconds for Gmail and Calendar, and every two minutes for Drive, which announces every save.

## Check that it works

The account list in the settings API reports `events` as `live`, `pending` or `unavailable`. To test, create an event in your primary calendar and look for a check in **Settings → Connectors → Google Calendar** a few seconds later. The metric `waddleby_operations_total{operation="webhook"}` counts announcements.
