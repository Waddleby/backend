# Event-driven Google Meet recaps

This is optional. The same topic and subscription also carry [Gmail events](events.md#gmail). With only [Google OAuth](web.md#google-oauth), Calendar checks for a recap about 20 minutes after an observed meeting ends. Enable the following path to bring that same check forward when Google produces the transcript. No browser extension, public endpoint or inbound port is required.

## Prepare Google Cloud

**Each Google app has its own.** Google accepts only a topic in the project of the app that an account signed in with. Repeat these steps in the project of every app whose accounts should report changes at once. The others keep their regular checks.

Use the project that owns the OAuth web client. [Google's subscription guide](https://developers.google.com/workspace/events/guides/create-subscription) lists billing and API prerequisites. Check Workspace policy and billing before creating resources. An administrator can create these once for a self-hosted installation. The [Meet transcript event](https://developers.google.com/workspace/events/guides/auth) uses the existing Meet account's `meetings.space.readonly` scope.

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

Create a key file for the reader. If your organization prohibits service account keys, keep timer-based recaps.

```sh
gcloud iam service-accounts keys create waddleby-reader.json --iam-account="$READER"
```

Open **Settings → Server → Google apps**, edit the app of this project and choose the file under **Advanced settings → Key for instant updates**. With the names from above the topic and the subscription can stay empty. Otherwise enter both in full, such as `projects/PROJECT_ID/topics/my-topic`. After saving, the app shows **instant updates**. Delete the downloaded file. Never paste it into a chat.

In web Settings, connect Google Meet, allow **Read meet transcript** and scheduled reads. In Google Calendar, allow scheduled reads and automatic checks for **List events**. Under **After meetings**, select that Meet account, turn on **Check as soon as Google finishes a transcript**, and save. Repeat for each calendar.

## Verify and disable

Use a consented test meeting visible to the connected calendar before it ends. Google transcription must have been turned on in Meet. The worker still checks the selected account, scheduled-read policy, exact meeting code and occurrence, quiet hours and budgets. A call that misses the scheduled midpoint or lacks an accessible transcript can be skipped. The app does not join, start transcription or send messages to participants.

The gateway checks eligible spaces about every two minutes, starting six hours before a meeting. It requests only `google.workspace.meet.transcript.v2.fileGenerated`, verifies the event through the Meet API and wakes the same one-shot recap as the timer. Workspace subscriptions use a 24-hour lifetime and are renewed near expiry for eligible spaces. The scheduled path stays available during outages. A transcript still being generated can get one more check 30 minutes later. Inspect Activity for one recap. Check the gateway log for subscription or delivery warnings. Avoid logging raw event payloads.

To stop, clear the event option and save. Old grants can no longer trigger recaps. Short-lived Workspace subscriptions are left to expire. To remove event delivery completely, remove the app under **Settings → Server** and add it again without the key, then retire the dedicated subscription, topic and subscriber key after confirming they are unused.
