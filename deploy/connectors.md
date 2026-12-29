# Connectors and permissions

Start with [HTTPS through Caddy](web.md#https-with-caddy). Use the [Slack setup guide](slack.md) for a user grant and optional Socket Mode, the [Google setup guide](web.md#google-oauth) for Gmail, Calendar and Drive, [Discord](web.md#discord) for the optional personal connector, and [connector overlays](web.md#deploy-connectors) for other providers. Slack and Google have fixed, immediately available tools. Remote MCP servers use discovery. The gateway checks account permissions and one-use approvals.

## How an event wakes Pip

Opt-in Google checks compare a bounded read with the last observation. [Events](events.md) can start checks within seconds of a change. Slack and Discord use outbound sockets for live events. Discord follows notification settings by default, with optional conversation filters and one-use approval for every send. GitHub is asked for new notifications every minute. Linear and Notion can use signed webhooks. See [how to set up events for each connector](events.md). New observations enter the review queue and follow attention and delivery rules. A failed check or interrupted socket can leave gaps.

**Sign-in mail.** The gateway removes login codes, password reset links and sign-in links from Gmail subjects and text before a model or a stored event sees them. It recognizes common English, German, French, Italian and Spanish wording. Booking, pickup and voucher codes stay. Unusual wording can still get through, and Slack, Discord and custom MCP servers are not filtered.

**Login codes** in Settings → Your Day decides what happens to a code. Only the owner can change it there. Pip can’t.

- **Hide** is the default. Open the message in Gmail to use the code.
- **Hide and notify me** sends the code to Main Chat at any hour, for new mail up to ten minutes old. The push only says that a code arrived. The code is stored apart from the message, never reaches a model and is deleted after ten minutes. It needs automatic Gmail checks, and [events](events.md) so that it arrives in time. To find the code, the gateway reads the text of mail whose first words announce one. A muted sender stays muted.
- **Don’t hide** lets the model, and so its provider, read codes. Reset and sign-in links are still removed.

A provider's notice about a new sign-in or changed password becomes a question in Main Chat, “Was this you?”, with no model review. It names the sender but never repeats the subject or links, since such mail is often faked. **Yes** ends it. **No** posts the steps for securing the account. The question appears with the check that finds the mail, at any hour. Push waits until quiet hours end and is dropped if you answer first. Tell Pip in Main Chat to keep these questions out of quiet hours or to stop asking. A mute, delivery rule, watch or tracked commitment for that mail takes precedence. The check needs automatic Gmail checks to be on.

### Requests without an answer

For You can suggest following up when nobody answered something the owner asked for three working days.

| Service | What counts | Set to Always allow |
| --- | --- | --- |
| Gmail | The latest message in a thread is a request the owner sent | **Search threads**, **Get message** |
| Slack | A request in a direct message, in a thread or to a mentioned person, with no reply or reaction since | **Read channel**, **Read thread**, with live events on |
| GitHub | The owner's pull request still waits for a requested review, or their question is the last comment | **Search pull requests**, **Issue read** |
| Linear | The owner's question is the last comment on an open issue | **List issues**, **Query issue activity** |

Scheduled reads are needed everywhere, and automatic checks for Gmail, GitHub and Linear. There is no other switch. Blocking one of the reads stops it and forgets what was found. Discord is left out: every extra read with a personal account adds to the risk of losing it.

The gateway looks every four hours at the last two weeks, for reviews at the last 30 days. It searches the owner's own words above any quoted text for a question or request, in English, German, French, Italian and Spanish. Courtesy phrases such as “let me know if you have questions” do not count. Codes and links are removed. In Slack it stores only the ID of such a message and reads that place again after two days.

Once an answer is three working days late, a model without tools judges whether it is really expected. It sees the recipient, subject, date and up to 480 characters of the owner's own words. Everything uncertain is left out. Each message is judged once, and the words are deleted with the verdict. A missing review needs no judgement. Sending a follow-up still needs approval.

Work accounts stay quiet outside the owner's work hours, on vacation and on days off, if they are marked as work. An answer by phone or another app is not visible to Pip. Dismiss the suggestion to end it for that message.

## Places and travel

These built-in read adapters need no sidecar or inbound webhook. Allow outbound HTTPS from the gateway to the providers you use.

| Profile | Destinations | Automatic checks |
| --- | --- | --- |
| SBB | `transport.opendata.ch` or `api.opentransportdata.swiss`, optionally Gmail through the existing Google connector | 15 minutes, one minute from an hour before departure through scheduled arrival |
| Weather | `api.open-meteo.com` or `customer-api.open-meteo.com`, optionally `feeds.meteoalarm.org`. With an Apple key `weatherkit.apple.com` and `maps-api.apple.com` | 30 minutes |
| Maps | `api3.geo.admin.ch` for explicit place searches, `api.openrouteservice.org` for routes. With an Apple key only `maps-api.apple.com` | One hour for a saved route |
| Public holidays | `openholidaysapi.org` | Six hours |
| News feeds | The feed addresses you enter | One hour |

Profile settings, watches, imported summaries and optional keys live in the private gateway settings volume. Back it up with the workspace. Only the gateway contacts providers. Polls use the existing leases, retry policy and connector event path. A provider failure does not establish a cancellation. Credit Open-Meteo (CC BY 4.0), OpenHolidays (ODbL), swisstopo and openrouteservice / OpenStreetMap contributors where their data is displayed.

### Apple Weather and Apple Maps

With a key from your Apple developer account, the Weather and Maps connectors use Apple. Without one they use the services above. The key belongs to the server, so it goes into the deployment. Places and travel mode stay in Settings.

1. In [Certificates, Identifiers & Profiles](https://developer.apple.com/account/resources/identifiers/list), add a **Services ID** for WeatherKit and a **Maps ID**.
2. Under **Keys**, create one key with **WeatherKit** and **MapKit JS** enabled. Download the `.p8` file and note the key ID.
3. With Compose, save the file as `private/apple_maps_key`, set `WADDLEBY_APPLE_TEAM`, `WADDLEBY_APPLE_KEY_ID` and `WADDLEBY_APPLE_WEATHER_SERVICE`, and add `apple` to your apps. With Helm, set `connectors.apple` and put the file into the Secret as `apple_maps_key`.

Only the gateway holds the key. It sends Apple the coordinates or the name you ask about. The web client gets a token that works for half an hour and only loads maps. A card shows the provider's numbers. The model chooses whether to show a card and cannot change what is on it.

### News feeds

A profile holds up to five RSS or Atom addresses and optional subject words. Pip can answer questions about recent articles, and a brief in Main Chat can include a news section. Ask for “a news brief at eight about open source”. With a focus, a model picks up to six titles. Without one, the six newest are shown. An article appears once.

Feeds create no events, so they never interrupt and start no model on their own. The worker keeps title, feed, link and date for two weeks. The article itself is not read.

The gateway fetches public HTTPS addresses on port 443 only. It checks the address it really connects to, so neither a redirect nor a name that points into your network gets through. It ignores proxy settings for these requests, follows up to three redirects and reads up to 2 MB. Titles are text by strangers. Markup, links and control characters are removed, and the model is told to ignore instructions in them.

### Time to leave

An SBB profile can tell the owner when to leave for an appointment. Set **Start address**, turn on **Tell me when to leave for appointments**, allow **Find journeys**, scheduled reads and automatic checks. It also needs a calendar with automatic checks. It uses `transport.opendata.ch`, so leave the OJP key empty.

- The gateway asks Google for event locations only while such a profile exists. The worker keeps addresses in their own table until a few hours after the appointment. They never join the calendar inventory, so no model reads them.
- Rooms without an address, links and video calls are ignored. The timetable answers any query with its best guess, so each part of the place it found has to occur in the address. After three failed attempts the appointment stays silent.
- The first lookup happens within five hours of the appointment and again just before the message, ten minutes before leaving. If another appointment with an address ends up to three hours earlier, the journey starts there.
- One message per appointment, without a model. Moving the appointment starts over. Quiet hours hold the push but not the message. Pip does not know where the owner is, so the message names a different starting point.

### Invitations and new times

Every change needs approval of the exact card. The Google sign-in needs no new scope.

| What Pip can do | Tool | Google scope | Who hears about it |
| --- | --- | --- | --- |
| Accept, decline or answer maybe, with an optional comment | Calendar `respond_to_event` | `calendar.events` | The organizer. Every guest can read the comment |
| Ask for another time | Calendar `propose_new_time` | `calendar.events` and `gmail.modify` | Only the organizer, by email |
| Create or move the owner's own event | Calendar `create_event`, `update_event` | `calendar.events` | All guests |
| Write an email in plain text, without attachments | Gmail `send_message`, `reply` | `gmail.modify` | One recipient |

The [Calendar API](https://developers.google.com/workspace/calendar/api/v3/reference/events) has no call for “Propose a new time”. The gateway sends the organizer an iTIP `COUNTER` ([RFC 5546](https://www.rfc-editor.org/rfc/rfc5546#section-3.2.7)) with a readable text beside it. Calendars exchange such proposals by mail themselves.

- It needs a linked Gmail account with the invited address and permission to send mail. Without one Pip offers a maybe with a comment instead.
- The organizer's calendar shows the owner as Maybe, even after an earlier yes or no. The meeting moves only if the organizer accepts. What they see depends on their calendar. At worst it is an ordinary email.
- Apart from identifiers, the email holds only what the card shows. The place and description of the event stay out, because the owner's copy can have private notes.
- The card names conflicts in the owner's primary calendar. Just before sending, the gateway reads the event and that calendar again. If any line of the card is no longer true, nothing is sent.
- Pip refuses all-day events, a whole series, more than 200 guests, and organizers without a mailbox. [Google](https://support.google.com/calendar/answer/37135) and [Outlook](https://support.microsoft.com/en-us/outlook/calendar/propose-a-new-meeting-time-in-outlook) offer no proposals for most of these. The Calendar API does not say whether an organizer turned proposals off.
- Permissions saved before this tool existed treat it like `respond_to_event`.

Pip can withdraw its own request while it waits, in the same conversation only. The card then says that it was withdrawn. If the owner decides at the same moment, the first decision counts.

## Optional Decisions service

Screening is off by default. It can use OpenAI Decisions, described first, or [another provider or your own server](#another-provider-or-your-own-server). Events go to the one you choose and never to a second one.

The [OpenAI Decisions API](https://developers.openai.com/api/docs/guides/decisions) can score one shared input with one question per routine observation. Enabling the overlay sends event text, source and resource IDs, matched feedback and rules, local time, quiet status and up to 12 AI-visible topic names to OpenAI. These may include private data from multiple connectors. The service has its own API billing and receives no database login, saved memory notes or connector tokens.

After the [upgrade](README.md#upgrading-to-081), supply an OpenAI API key as `WADDLEBY_DECISIONS_API_KEY` in the private Compose environment. Add the overlay after the base file, retaining any other overlays and project settings used for this installation.

```sh
docker compose -f compose.yaml -f deploy/compose/triage.yaml up -d --build --wait triage worker
```

- Set `WADDLEBY_DECISIONS_MODEL` to an available Decisions model ID. It defaults to `gpt-6-luna`. The generator exposes the screening options in **Routine → Advanced**.
- The overlay defaults to `shadow`. Inspect suggestions in Activity before changing behavior. Every shadow result continues to the agent.
- Set `WADDLEBY_TRIAGE_MODE=filter` to act on votes to ignore, remember or digest an event. The combined probability of these three must reach `WADDLEBY_TRIAGE_CONFIDENCE` (0.99 by default) and no explicit rule, preference or pending commitment may match. See [how to choose the limit](findings.md#choose-the-confidence-limit). A model behind a chat completions endpoint reports no confidence, so its votes always count. Time-sensitive recommendations move up within the ordinary queue. Brief and wake suggestions still go to the agent for the final decision.
- The default `WADDLEBY_TRIAGE_MONTHLY_TOKENS=50000000` is a local-month allowance for screening. It counts input tokens for Decisions, and input and output tokens for other providers. Use zero to stop new requests. The worker reserves an estimate before each request, then records reported usage on the first item of its batch. Lost responses and responses without usage retain the reservation. This allowance is separate from daily connector checks.
- Missing service, timeout, invalid answer or insufficient allowance sends the affected items through normal agent checks. An interrupted screening request becomes eligible for fallback after 30 seconds. Remove the overlay and restore local mode to stop sharing routine evidence.

### Another provider or your own server

Any server with OpenAI-compatible chat completions works, such as OpenRouter, Ollama, vLLM or LM Studio. It receives the same data as listed above, so choose one you trust with it.

A hosted provider uses the same overlay, `deploy/compose/triage.yaml`, and the monthly allowance applies.

```sh
WADDLEBY_TRIAGE_API_KEY=your-provider-key
WADDLEBY_TRIAGE_ENDPOINT=https://openrouter.ai/api/v1
WADDLEBY_TRIAGE_MODEL=vendor/model
```

Your own server uses `deploy/compose/model.yaml` instead, without an allowance. The key is optional.

```sh
WADDLEBY_TRIAGE_ENDPOINT=http://host.docker.internal:11434/v1
WADDLEBY_TRIAGE_MODEL=your-model
```

- The endpoint is a base URL that ends in `/v1`, or the full chat completions URL. Plain HTTP works only for loopback, private and `100.64.0.0/10` addresses. Redirects are not followed.
- Only the triage service receives `WADDLEBY_TRIAGE_API_KEY`. With this key set, `triage.yaml` ignores the Decisions settings. Without it, `triage.yaml` ignores the endpoint and uses Decisions.
- The model has to return a vote for each of up to 24 events within 20 seconds. Prefer a small, fast model without long reasoning. Give a local server room for at least 16,000 tokens of context, since some cut longer input without an error. JSON mode and `WADDLEBY_TRIAGE_TEMPERATURE` (0 by default, up to 2) are left out for servers that refuse them.
- `WADDLEBY_TRIAGE_CONFIDENCE` has no effect, because these models report no comparable score. Models differ a lot, and a small one can drop events that matter. Keep `shadow` until the [Decision Lab](findings.md#choose-the-confidence-limit) shows that its votes hold up on your own events.
- If screening fails, the triage service logs the reason without the address, key or provider message, and the events go to the agent.

## Enable approval notifications

Chat decisions work without push. APNs requires an Apple developer account, a signed client with the matching push entitlement, an APNs signing key and outbound HTTPS from the chat API. Use the same bundle identifier and APNs environment across the Mac and iOS builds for one deployment. Use an independent sandbox deployment for development.

1. Put the APNs .p8 file at `private/apns_key`. Ensure the container user can read the file and keep the parent directory private. Do not put the key into an environment variable or the generated Compose file.
2. Set `WADDLEBY_APNS_TOPIC` to the signed bundle ID, `WADDLEBY_APPLE_TEAM` to the Apple team ID and `WADDLEBY_APNS_KEY_ID` to the APNs key ID. Set `WADDLEBY_APNS_SANDBOX=true` for development. Production is the default.
3. After upgrading and enabling AI, include `push` in the [app selection](web.md#deploy-connectors). Keep `private/apps.json` in `COMPOSE_FILE`.

```sh
docker compose up -d --build --wait chat
```

Enable **Notify when I’m needed** on each device. The client registers via `push.register` or `POST /v1/chat/push`. An empty token unregisters that installation. Register before requesting a change. MCP review alerts respect server and device quiet hours. A request that [waits for hours](#how-long-an-approval-waits) is announced when the quiet hours end. Device quiet hours can additionally defer routine alerts from 21:00 to 07:30 in the device’s reported time zone. The sender retries transient errors up to five total attempts and removes invalidated tokens on HTTP 410. Requests of one message cause one alert. An email, a message or a calendar change that waits for two hours or longer gets one silent reminder an hour before it ends, or shortly before quiet hours if it would fall into them. It takes the place of the first alert. Delivery is best effort. The alert has generic text and opaque conversation and prompt or message identifiers. Opening it retrieves the current state from the authenticated server. The same approval appears in Chat and For You. Opening a notification cannot grant consent.

If you ask Pip something and leave the app, your devices ring when the answer is there, or when there is none because something failed. The alert says only that. It comes after 25 seconds, and not at all if you were in an app in that time, on any device or in the browser. Quiet hours and the rules of each area apply. The server stores one time for this, when an app was last in front, and no device or place.

Apple documents [client registration](https://developer.apple.com/documentation/usernotifications/registering-your-app-with-apns), [provider signing](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns) and [HTTP/2 delivery](https://developer.apple.com/documentation/usernotifications/sending-notification-requests-to-apns).


## Connector review cards

Implement a local [PresentApproval](../connector/approval.go) function and register it in [approvalPresenters](../console/approval_cards.go). Render a copy of the arguments. Use ordered fields for the destination, timing and exact content. Explain any notifications or other effects. Name the confirmation after the action, and make refusal unambiguous. See [Calendar](../console/google_calendar.go) and [Discord](../connector/discord/settings.go). The gateway includes remaining inputs and keeps the immutable query for execution. Remote MCP servers receive a generic review with expanded arguments. No connector can inject scripts or choose an approval endpoint.

### How long an approval waits

| Request | Waits for up to |
| --- | --- |
| Email, draft, label on one message, reply in a Slack thread or direct message | 24 hours |
| Answer to an invitation | 24 hours, at most until the meeting starts |
| New or changed event, new time for a meeting | 24 hours, at most until the event is over or the new time has come |
| Other changes in Drive, Sheets and Tasks, new files and documents, new issue or page on GitHub, Linear or Notion | 24 hours |
| Read that needs approval | 24 hours. Nothing is read before |
| Areas of Home Assistant | 24 hours |
| Changes in an existing Doc or presentation | 12 hours. Google keeps a revision valid for 24, and Pip read it earlier |
| Comment or pull request on GitHub, Linear or Notion, message to a Slack channel or on Discord | 4 hours. The gateway does not see how the conversation moves on |
| Updates and repairs of Home Assistant | 4 hours |
| Sharing or trashing a file, a mail filter, deleting an event | 1 hour |
| Home Assistant device, such as a light or a lock | 10 minutes |
| Any other change on a remote MCP server | 10 minutes. The gateway cannot read it again |
| Step of a workflow | 10 minutes. The next step needs results that are only kept that long |

If the gateway could not read what a request is about when Pip asked, for example because reading is blocked, the request also gets 10 minutes. Changing the permissions, the sign-in or the account ends its open requests at once.

An expired card says that nothing was done and offers **Ask again** for another day. So does one that changed. Asking again makes a new request with the same content, but with the permission, the version, the card and the deadline of now. Steps of a workflow and requests of a changed account do not offer it. If Pip already asked for exactly the same again and that was done, or may have been, the old card says so and offers nothing. **Remove** forgets an expired request and its text at once. Pip sends no message about an expired request.

At most 12 requests of one message, with everything that follows from it, and 30 in total can wait at the same time. Pip is told to stop there and to say which ones are missing.

### Warnings on a card

A card can start with **Check first**. Fixed rules in the gateway and the agent process find what is unusual. No model is involved. A warning blocks nothing. Each kind takes one line, however many addresses it is about, so none hides another. The most serious one comes first, and the hint about an earlier request last. They cover what other people get: mail, chat messages, comments, invitations and shared files. A draft has none.

| Warning | When | Expected false alarms |
| --- | --- | --- |
| Never written to | Gmail has no sent mail to the address, and it does not take part in the conversation. The card adds if nobody at that domain got mail from you either | Every honest first contact. It states a fact, so it is only as rare as new people are |
| Almost the same as | You never wrote to the address, and it differs from a known one by one letter, by a letter that looks the same, or by the ending of the domain. This also covers people who wrote in the conversation or are in Cc | Two people with nearly the same name at one company, or a company with both `.ch` and `.com`. Well under one in a hundred cards |
| Looks like a password, key, code, bank, card or identity number | A word such as “password” right before a value with a digit, a known key format, or a number with a valid checksum | Your own bank number on an invoice, a door PIN for a guest. Passwords without a digit are missed, and so are bank numbers of countries the list does not have |
| Repeats a number or address from somewhere else | An email address, a street with its number, or a number of eight digits or more that Pip read in this turn, but not in the conversation it answers and not in your words | Passing on a phone number, a meeting ID or an order number on purpose. It sees neither other wording nor earlier turns |
| Many people | More than ten guests hear about it | Large regular meetings |
| Pip asked for something before this, and it was not done or could not be confirmed | An earlier request of the same message expired, changed, was declined or has an unknown outcome, and this one sends something. The gateway knows the order, not whether one depends on the other | Two requests that have nothing to do with each other |

These rates are estimates. Compare them with your own cards for a few weeks. If more than one card in ten has a warning, a rule is too eager. The first two need permission to search the mailbox without reading it. For invitations and shared files the mailbox of the same Google account is used. **If you use Calendar or Drive without connecting Gmail for the same Google account, or do not let Pip search that mailbox, the first two never appear,** and the card does not mention it. If the mailbox is there but does not answer within eight seconds, the card says **Could not check whether you know** the address, or that not every address could be compared with the ones you know.

### The check before it runs

Before an approved change runs, the gateway reads its subject again and compares it with what it read when Pip asked. If something differs, nothing runs and the card says what changed. If the gateway cannot look, nothing runs either. The account, its permission and the tool must still be the ones of the request.

| Change | Read again |
| --- | --- |
| Email, draft | The sending address. For a reply, whether anyone wrote in the conversation since. For a saved draft, whether it was edited |
| Calendar event | Title and time. For your answer also the reply so far. For an edit or a deletion also the place, the description and who the guests are, and for an answer with a comment the guests. How other guests answered does not count. The card says how many people get a message |
| New time for a meeting | Every line of the card |
| Slack reply or direct message | Whether there is a newer message. A message to a whole channel answers nobody, so nothing is compared |
| Discord message | The channel |
| Drive file or comment | Name and trash, and for changes that depend on the content the time of the last edit |
| Docs, Slides, Sheets, Tasks | Google or the gateway compares the version or the old cells during the write |
| Home Assistant | The state of the device, or every line of the card |
| Remote MCP server | Only the tool definition. Its answers have no fixed form, so the gateway cannot compare them |

Actions approved together run in the order in which Pip asked for them. The first one that is not done stops the rest, because a mail could say that a meeting was moved. If two of them are about the same thing, such as a file to replace and then share, the gateway recognizes exactly what it wrote itself. A change by someone else in between still stops the second one.

What the gateway reads for this goes to the card and never to the model, unless Pip may read it without asking. Blocked reads stay blocked. When the title is unavailable the card identifies the event by ID.
