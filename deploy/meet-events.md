# Event-driven Google Meet recaps

This is optional. The same topic and subscription also carry [Gmail events](google-events.md#gmail). With only [Google OAuth](web.md#google-oauth), Calendar checks for a recap about 20 minutes after an observed meeting ends. Enable the following path to bring that same check forward when Google produces the transcript. No browser extension, public endpoint or inbound port is required.

## Prepare Google Cloud

Use the project that owns the existing OAuth web client. [Google's subscription guide](https://developers.google.com/workspace/events/guides/create-subscription) lists billing and API prerequisites. Check Workspace policy and billing before creating resources. An administrator can create these once for a self-hosted installation. The [Meet transcript event](https://developers.google.com/workspace/events/guides/auth) uses the existing Meet account's `meetings.space.readonly` scope.

Use a dedicated topic and pull subscription. The listener handles Meet and Gmail events and acknowledges anything else on that subscription. Never share it with another application. In the correct, billing-enabled project, the following is a one-time example for a new installation.

```sh
PROJECT="$(gcloud config get-value project)"
printf 'Selected project %s\n' "$PROJECT"
```

Confirm the project before continuing. Skip creation steps for resources you already have.

```sh
gcloud services enable meet.googleapis.com workspaceevents.googleapis.com pubsub.googleapis.com
gcloud pubsub topics create waddleby-meet
gcloud pubsub topics add-iam-policy-binding waddleby-meet \
  --member=serviceAccount:meet-api-event-push@system.gserviceaccount.com \
  --role=roles/pubsub.publisher
gcloud pubsub subscriptions create waddleby-meet-pull --topic=waddleby-meet \
  --ack-deadline=120 --enable-message-ordering
gcloud iam service-accounts create waddleby-meet-pull
READER="waddleby-meet-pull@${PROJECT}.iam.gserviceaccount.com"
gcloud pubsub subscriptions add-iam-policy-binding waddleby-meet-pull \
  --member="serviceAccount:$READER" --role=roles/pubsub.subscriber
```

The subscriber needs [consume permission on this subscription](https://docs.cloud.google.com/pubsub/docs/access-control). Do not grant it project-wide access or domain-wide delegation. Use the service account JSON only for Pub/Sub. Google user OAuth continues to authorize the meeting subscriptions and transcript reads.

## Configure the server

On the Docker host in the backend directory, provision the subscriber JSON as `private/google_pubsub.json`. If local service account keys are permitted, one way to create that file on the host with the correct gcloud project and `READER` selected is below. Never paste the key in chat or into the web form. Keep the existing OAuth JSON separate. If keys are prohibited, keep timer-based recaps.

```sh
umask 077
test -n "$READER" && test ! -e private/google_pubsub.json &&
  gcloud iam service-accounts keys create private/google_pubsub.json --iam-account="$READER" &&
  chmod 444 private/google_pubsub.json
```

Keep the private directory at mode 0700. The Compose secret mount needs to be readable by the unprivileged container. Include both `google` and `meet-events` in the [app selection](web.md#deploy-connectors). For a Google-only setup run `python3 deploy/prepare.py --apps google meet-events`. Keep `private/apps.json` in `COMPOSE_FILE`. Set the following values in `.env`, replacing `PROJECT_ID` with the actual project ID.

```dotenv
WADDLEBY_MEET_EVENTS_TOPIC=projects/PROJECT_ID/topics/waddleby-meet
WADDLEBY_MEET_EVENTS_SUBSCRIPTION=projects/PROJECT_ID/subscriptions/waddleby-meet-pull
```

Run `docker compose config --quiet` and `docker compose up -d --build --wait gateway`. Only the gateway needs the new secret. In web Settings, connect Google Meet, allow **Read meet transcript** and scheduled reads. In Google Calendar, allow scheduled reads and automatic checks for **List events**. Under **After meetings**, select that Meet account, turn on **Check as soon as Google finishes a transcript**, and save. Repeat for each calendar.

## Verify and disable

Use a consented test meeting visible to the connected calendar before it ends. Google transcription must have been turned on in Meet. The worker still checks the selected account, scheduled-read policy, exact meeting code and occurrence, quiet hours and budgets. A call that misses the scheduled midpoint or lacks an accessible transcript can be skipped. The app does not join, start transcription or send messages to participants.

The gateway checks eligible spaces about every two minutes, starting six hours before a meeting. It requests only `google.workspace.meet.transcript.v2.fileGenerated`, verifies the event through the Meet API and wakes the same one-shot recap as the timer. Workspace subscriptions use a 24-hour lifetime and are renewed near expiry for eligible spaces. The scheduled path stays available during outages. A transcript still being generated can get one more check 30 minutes later. Inspect Activity for one recap. Check the chat service log for subscription or delivery warnings. Avoid logging raw event payloads.

To stop, clear the event option and save. Old grants can no longer trigger recaps. Short-lived Workspace subscriptions are left to expire. To remove event delivery completely, remove the optional overlay, recreate the gateway and retire the dedicated subscription, topic and subscriber key after confirming they are unused.
