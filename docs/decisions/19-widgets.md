# 19 · One interface for widgets and prompts

**Decided on 27 December 2026. All five steps are implemented. Step 3 covers Google Calendar, Google Tasks, Home Assistant and feeds so far.** A connector should be able to show its answer as a card by writing one Go function. Today a new card needs changes in about 18 places across three repositories. Personal apps go away.

## What we have

| Surface | Defined in | Drawn by | Problem |
| --- | --- | --- | --- |
| **Cards** (`message.panel`), 12 kinds | [panel.go](../../agenttools/panel.go), [card.go](../../agenttools/card.go), [coding.go](../../agenttools/coding.go) | `messages.js`, `cards.ts`, `found.ts`, `threads.ts`. On Apple `AnswerCard` and seven card files | One optional field per kind. Each client repeats the list of kinds |
| **Questions and internal proposals** (`request.presentation`) | [questions.go](../../chat/questions.go) | `requests.ts`, `RequestCard.swift` | Separate shape, separate renderer |
| **Connector approvals** (`ApprovalCard`) | [approval.go](../../connector/approval.go), [approval_cards.go](../../gateway/approval_cards.go) | `settings/gateway.js`, `ToolReview.swift` | The best interface of the four: adapters fill in fields and clients draw them. Only approvals use it |
| **Personal apps** (`waddleby` blocks) | `chat/programs.go`, `sandbox/` (removed) | `programs.js`, `ArtifactRuntime.swift` | A second UI system with HTML, timers and its own grants. Unused |

What the code shows:

- **Adding a kind is expensive.** `journeys` needed a type, a `Panel` field, a check in `Valid`, two schema entries and two tool descriptions. The web needed a branch and a renderer. Apple needed a field, a coding key, a decode line, a validity case, a view and its branch, a short line, a symbol and a subject.
- **Only four services can show a card.** `keepCard` in [cards.go](../../chat/cards.go) checks for weather, maps and sbb by name. T3 Code has its own copy, `keepThreads`. Calendar, mail, tasks, Home Assistant, GitHub, Linear, Notion and feeds have no path.
- **The card travels inside the text for the model.** The worker parses each result, takes the card out and encodes the rest again. The list of names is also what stops a foreign MCP server from supplying a card.
- **Producers describe each card twice**, once as data and once as `rows` for clients that cannot draw it. The voice reads those rows too.
- **Three kinds have no producer.** `results`, `pictures` and `browser` are in the contract and in both clients. No server fills them.
- **Live updates exist for one kind.** `codingCard` joins the current thread in SQL, and both clients look it up again.
- **One of two approval paths looks unreachable.** `connector_write` needs an account that lists `operations`. Discord is the only adapter that sets them, and [discord.go](../../gateway/discord.go) clears them ("Never expose the legacy write queue"). [state.go](../../gateway/state.go) refuses them from Discord and Home Assistant. Only tests supply them. Both clients still carry a full renderer for it.

## Decision

1. **A widget is a frame with blocks.** Clients draw a small, fixed set of blocks. Connectors combine them. A new connector widget needs no client change.
2. **A widget shows. A prompt decides.** Both use the same blocks, but they stay separate types. A widget never holds a command or permission.
3. **The gateway produces widgets** next to the text for the model, never inside it.
4. **Personal apps are removed**, with the sandbox, its three dependencies and the HTML frame.

Alternatives we considered:

| Option | Why not |
| --- | --- |
| One kind per connector, as today | Every connector costs a Swift and a TypeScript renderer |
| One type for widgets and prompts | Display data and authority would share one validator. A mistake in a card could then become an approval |
| Server HTML, or [MCP Apps](https://futureagi.com/blog/mcp-apps/) with `ui://` resources | Brings back the sandboxed frame we are removing. It isn't native and cannot be read aloud. Reconsider when an app we use needs it |

## Widgets

One widget answers one question. It has one thing to see first, and everything else is set around it.

### Wire format

`message.widget` replaces `message.panel`. A message has one, as today. A call shows a list of them because it collects them from several replies.

```json
{
  "key": "calendar_0123456789abcdef/2031-05-03",
  "symbol": "calendar",
  "title": "Today",
  "detail": "Saturday, 3 May",
  "zone": "Europe/Zurich",
  "blocks": [
    {"type": "list", "style": "agenda", "items": [
      {"title": "Site visit", "detail": "Pier 1, Lucerne",
       "start": "2031-05-03T14:00:00+02:00", "end": "2031-05-03T15:30:00+02:00",
       "badge": {"text": "Overlaps", "tone": "warning"},
       "link": {"kind": "web", "url": "https://calendar.google.com/…", "own": true}}
    ]}
  ],
  "links": [{"kind": "web", "label": "Open calendar", "url": "https://calendar.google.com/", "own": true}],
  "source": {"name": "Google Calendar", "account": "Studio", "checkedAt": "2031-05-03T10:39:00+02:00"},
  "summary": "4 events. Next: Site visit at 14:00",
  "text": ["14:00 to 15:30 Site visit, Pier 1, Lucerne, overlaps"]
}
```

| Field | Rule |
| --- | --- |
| `key` | What the widget is about. In a call, a newer widget with the same key replaces the older one. The presenter names the thing, the gateway puts the account in front, so two accounts never collide |
| `lead` | A value. The one thing to see first, such as 21 min or CHF 612. Leave it out if a row or a block already does that |
| `status` | One short line with a tone, for a thing that has a state. With `since` and `until` the client adds how long it lasts or took |
| `zone` | Show every time in this zone. Required if a block has times. `forecast` and `trips` bring their own |
| `summary` | One sentence for a minimized call, VoiceOver and a client that knows none of the blocks. Required |
| `text` | Up to 12 lines, written by the server from the blocks. The voice uses them. A producer never writes them |
| `source` | Set by the gateway, never by a presenter or the model. A view that Pip wrote has none, so the client can tell them apart |
| `links` | Up to two. The first one is the button |

### Values

Times, prices and amounts are data, not words. The client formats them for the device and decides what "today", "now" and "past" mean when someone looks, not when the answer was written.

A value is one object with a `kind`. An unknown kind is left out and the rest of the row stays.

| Kind | Fields |
| --- | --- |
| `time` | `at`. Shown as a time today, otherwise as a day |
| `date` | `date`, a civil day without a zone |
| `duration` | `seconds` |
| `distance` | `meters` |
| `money` | `amount` as a decimal string, `currency` |
| `number` | `number`, `unit`, `digits` |
| `text` | `text`, for what fits none of these |

### Tones

`info` Pip works on it. `attention` waits for the owner. `warning` something changed or is late. `good`, `bad`. An unknown tone is neutral. A tone always comes with a word, never color alone.

### Blocks

| Block | Content | Replaces |
| --- | --- | --- |
| `list` | Items with `title`, `detail`, `value`, `note`, `badge`, `link`. Style `plain`, `agenda` or `numbered`. An agenda item has `start` and `end`, or `date` and an exclusive `endDate` for all day. `omitted` counts what was not sent | `comparison`, `timeline`, the places under a map |
| `chart` | `bars` with label, value and optional detail. `line` with a value over time, and its low and high if several readings are one point. `spans` for states such as open and closed. Gaps stay gaps. Money is a decimal string | `chart`, `budget` |
| `map` | Places. Or a route: named ends, path, `meters`, `seconds`, `mode` | `map`, `route` |
| `facts` | Label and text | Approval fields |
| `forecast` | As `Forecast` today | `weather` |
| `trips` | As `Journeys` today | `journeys` |
| `text` | One plain paragraph | Last words of a coding thread |
| `pictures` | Up to 6 images the owner sent before, each a chat `file` with a caption | `pictures` |

Limits: 4 blocks, 12 items, 120 chart points, 400 path points.

**Designed, built later.** Offers and pictures from the web have no producer yet. Their list fields (`picture`, `best`, `pick`, and `price`, `delivery` and `total` as separate amounts) and a `link` for each picture come with the first server that fills them. Until then the unused `results` and `browser` cards leave the contract and both clients. "Cheapest found" needs a known total in every row.

`forecast` and `trips` stay special because their layout carries meaning: the temperature range, and choosing a train. Add a special block only for that reason. `browser` is dropped until browser work has its own plan.

A client skips a block it does not know. If none is left, it shows title, status, `summary` and links. The message text always stands on its own.

### Links

A link names a target. The client builds the address, as it does for T3 Code today.

| Kind | Fields |
| --- | --- |
| `web` | `url`. Only `https`, with a host, without a user name, up to 2,000 characters. The client shows the host unless `own` is set. The gateway sets `own` from a fixed list of hosts per service, never from the result |
| `maps` | Destination, optional start and mode |
| `t3code` | Environment and thread. The label is the verb, the client adds where it opens |
| `waddleby` | Topic, document or work item. Opening it checks access as usual |

Only our own presenters choose a kind. Text from a provider can fill a `web` address and nothing else.

### How it looks

Mockups for web, iPhone, Mac and calls are drawn by one small renderer from the same JSON as above.

- **Frame.** Symbol, title and detail, then `lead` on the right. A map goes to the top edge and needs no symbol.
- **Rows** reach both edges. A linked row is one target. Five rows show, then "Show 3 more" opens the rest in place. `omitted` rows are only counted: "2 more in Google Tasks". An agenda always shows the current or next event.
- **Agenda.** Past events are quiet and the current one is marked. Both change while the card stays open.
- **Badges** are colored words, not pills. With a long title or large text they move below it. So do values and prices.
- **Foot.** The button, then the source and when it was checked. Without the source if the button already names it.
- **Old data** says how old it is and its number turns quiet.
- **Web** uses pine for selection, blue for data and yellow only for the owner's move. **Apple** uses system type, system blue and inset dividers. Mac is denser, with plain symbols and smaller corners. In a call the card is dark on Pip's blue and links are white.
- **Contrast.** 4.5:1 for text and 3:1 for chart marks and arrows, in light, dark and in a call. White on Apple's default blue is only 3.9:1, so filled buttons use a darker one.
- **Reading order.** A row is one element: title, time, place, badge. A chart reads its current, lowest and highest value with their times. Layout and arrows mirror right to left. Time in a chart runs with the reading direction.

### Go

```go
// Package widget is display data for the owner. It carries no commands or permissions.
package widget

type Widget struct {
	Key, Symbol, Title, Detail, Summary string
	Zone   string
	Lead   *Value // nil if a block already shows the main thing
	Status *Badge
	Blocks Blocks
	Links  []Link
}

// Block is one of the types in this package. Blocks writes and reads the
// "type" field and has the only list of them.
type Block interface {
	kind() string
	check() error
	lines(*time.Location) []string
}

// Value is one struct with a kind. Build it with Time, Date, Duration,
// Distance, Money, Number or Text.
type Value struct{ /* kind and the fields of that kind */ }

// Clean checks limits, coordinates and links, and removes control and
// direction characters from display text.
func (w *Widget) Clean() error // also writes Text
```

The gateway adds what a presenter must not decide: account, source, time and `own` links. One function writes the outgoing JSON, including `text`.

A connector has one entry, next to its approval presenter, which keeps its signature:

```go
// gateway/presenters.go. Replaces approvalPresenters.
type presenter struct {
	Read     func(read) *widget.Widget
	Approval connector.PresentApproval
}

type read struct {
	Tool         string
	Args, Result jsontext.Value
	Now          time.Time // in the owner's zone
}
```

This is a complete connector widget:

```go
func taskWidget(r read) *widget.Widget {
	var page struct {
		Items []struct {
			Title string `json:"title"`
			Due   string `json:"due"`
		} `json:"items"`
	}
	if r.Tool != "list_tasks" || json.Unmarshal(r.Result, &page) != nil || len(page.Items) == 0 {
		return nil
	}
	list := widget.List{}
	for _, t := range page.Items {
		item := widget.Item{Title: t.Title}
		// Google writes a day as midnight UTC. As an instant it would be the day before in New York.
		if day, _, ok := strings.Cut(t.Due, "T"); ok {
			item.Value = widget.Date(day)
			if day < r.Now.Format(time.DateOnly) {
				item.Badge = &widget.Badge{Text: "Overdue", Tone: widget.Warning}
			}
		}
		list.Items = append(list.Items, item)
	}
	return &widget.Widget{Key: "tasks", Symbol: "tasks", Title: "Tasks", Summary: widget.Count(len(list.Items), "open task"), Blocks: widget.Blocks{list}}
}
```

A presenter copies named fields and never forwards a whole result. If a provider changes its format, it returns nothing and the reply is text, as today. An MCP server without a presenter in our code gets no widget. Weather, maps, sbb and T3 Code have typed results already and return a widget directly.

### From the gateway to the message

```go
type ToolResult struct {
	Text  string
	Views []View // a widget, and the ID in the text it belongs to
}
type Gateway func(context.Context, Scope, ToolQuery) (ToolResult, error)
```

1. The gateway reads, then calls the presenter. Scheduled reads skip this.
2. A read that needed approval, such as `get_event`, returns through `mcp_result`. Its widget is made at that moment from the stored query and result. It never enters the approval journal.
3. The bus carried 64 KiB of text. JSON inside JSON needs room for its escapes, so the envelope may have 192 KiB while the text keeps its 64. A widget is dropped before the text is.
4. The worker holds the widget and adds a line to the text: `View: card-1`, or `View: card-1 for mcp:1` when the text has several things. No title from a provider is in that line. This replaces `keepCard`, `keepThreads` and the list of names.
5. The model picks with `show_card`. The rule for when to show one moves into that tool and out of each connector tool.
6. `present` keeps its simple input for charts, budgets, comparisons, timelines and maps. Go turns it into blocks, so clients see one format. Both tool names stay, so eval baselines stay comparable.

### Storage

```sql
CREATE TABLE chat_widgets(
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 connector text, thread text -- only for a coding thread
);
```

- **Old cards keep everything.** The migration converts each panel in Go with the same functions that make new widgets, forecast, train and thread data included. `chat_panels` is dropped one release later, after that worked on the real database.
- **Coding threads stay live as they are**, through the join on account and thread. The result is projected into a widget, and `workspace.widgets` has the newest state of recent ones. A general live system waits until a second connector needs one.
- **Erasing** a message only marks it, so erasing must delete its widget too. History already hides erased messages.
- **A disconnected account** leaves old widgets as they were, like the words of the reply. They are never refreshed from another account.
- **Mail** passes the code and link redaction before a widget is made, even if the owner lets the model read codes, because a widget is kept.

### Clients

Each client has one switch, over blocks.

```ts
// app-web/src/widgets/index.ts
const blocks: { [T in Block['type']]: (block: Extract<Block, { type: T }>, frame: Frame) => Node }
export function widgetView(w: Widget, place: 'chat' | 'call' | 'prompt'): HTMLElement
```

```swift
// app-apple/Sources/Widgets/WidgetView.swift
enum WidgetBlock: Decodable { case facts(Facts), list(ItemList), chart(ChartData), map(MapData), forecast(Forecast), trips(Journeys), pictures(Pictures), text(String), unknown }
struct WidgetView: View { let widget: Widget }   // the frame, in chat, call and prompt
```

`AnswerCard`'s chain, `MessagePanel.valid`, `ShownCard.line`, `symbol` and `subject` go away. The server now sends them. The card surface, picture loading, map frame and colors stay and become the shared parts.

## Prompts

A prompt is anything that waits for the owner. As with [ongoing work](18-always-on-tasks.md), one list is derived on each read from the two engines, `chat_requests` and gateway reviews. The engines keep their own rules, storage and expiry.

| Kind | For | Owner can |
| --- | --- | --- |
| `question` | `ask_feedback`, with choices, date or checklist | Answer with choices and a note, or decline |
| `approval` | Gateway reviews, one or a group | Approve or decline. Edit where the engine allows it |
| `elsewhere` | Coding agents in T3 Code, with their questions and outcome | Open the link or dismiss |

What the old queue left behind is shown as a settled `approval` that says what happened. Two dates for one booking used to prepare a draft email. Now it is a `question` with both dates.

**What can be read, and for how long.** The gateway deliberately forgets arguments once a review is decided. The API follows that.

| Reading | Contains |
| --- | --- |
| List, always | Kind, state, `title`, `line`, `account`, expiry, group, `result`, and a question with its choices |
| `prompt.get` while pending | All fields, effect, exact account, tool and arguments, what can be edited |
| `prompt.get` later | The same as the list. After that, gone |

```json
{
  "id": "…", "version": 1, "kind": "approval", "state": "pending",
  "topicId": "…", "groupId": "…", "expiresAt": "…",
  "symbol": "mail", "title": "Send email", "line": "To lake.hotel@example.org", "account": "Gmail · Studio",
  "details": {
    "fields": [{"label": "From", "value": "lea@studio.example"}, {"label": "To", "value": "lake.hotel@example.org"}],
    "effect": "Sends one message.",
    "edit": {"label": "Message", "value": "…"},
    "exact": {"account": "…", "tool": "send_message", "arguments": "{…}"},
    "approve": {"label": "Send"}, "decline": {"label": "Don’t send"}
  }
}
```

**No revision.** A pending prompt never changes under its ID, so the ID alone says what was seen. The first design had a `rev` that could never differ.

**States:** `pending`, `running`, `done`, `declined`, `expired`, `changed`, `unknown`. An unknown state, kind or version stays readable without actions.

**Approvals look like widgets but are checked harder.** They share the drawing of `facts`, not its cleaning. A hidden direction character is shown as `\u202e`, never removed, and blocks editing. If a field is unknown or `exact` is missing, Approve is off. Mail always shows the sending address, and Cc, Bcc and attachments if there are any. If Google does not confirm the address, the field says so and names the account. In a group every action starts on **Later**, because one button must not approve what is out of sight.

**Deciding.** `POST /v1/chat/prompts` is a thin adapter in front of the two engines. It has no socket method. An approved action can take 45 seconds, and the socket answers one request after the other.

```json
{"commandId": "…", "decisions": [
  {"id": "…", "action": "approve", "text": "Edited message"},
  {"id": "…", "action": "decline"}
]}
```

- `answer` takes `selections` and `text`. `approve` takes `text` only if `edit` was offered, and never with a hidden character. `decline` and `dismiss` take neither.
- One call is one question or one group from the gateway. Mixed engines and unknown or repeated IDs are refused before anything runs.
- The reply has one outcome per decision, because one email can succeed while the next has expired.
- The same `commandId` with the same content returns the recorded outcomes and runs nothing. With other content it is refused. The receipt is written before an approval leaves for the gateway. If its reply is lost, the repeated command asks the gateway what happened. It runs only if everything is still pending. What it learns for certain is kept, because the gateway forgets. If the outcome is no longer known, the answer is `unknown`. A receipt is never deleted, and it does not repeat the words of an answer.
- Reservation, journal, policy checks and dispatch in the gateway stay as they are.

Rules that do not change: the server runs the stored call, a client never sends a payload or destination, closing decides nothing, and a spoken or typed message can answer a question but never approve.

**In the conversation** an approval is one row with title, line, account and **Review**. Afterwards the row stays and says what happened. `unknown` reads "Couldn’t confirm" with what to check, and never offers to try again. Several choices use square boxes and say "Choose one or more".

## First connector widgets

| Service | Read | Widget |
| --- | --- | --- |
| Calendar | `list_events`, `search_events`, `get_event` | Day list with time, place and conflicts |
| Home Assistant | Device history | Line chart for numbers, list of changes for on and off |
| Tasks | `list_tasks` | List with due dates |
| Feeds | `list_articles` | List with source and link |
| Gmail | `search_threads` | Sender, subject and date. No message text |
| GitHub, Linear | Issue and pull request reads | List with state, key and link |
| Notion, Drive | Search, recent files | List with link and last change |

Start with the first four. We control those formats. GitHub, Linear and Notion return whatever their server sends, so record real results as fixtures first, with invented content.

## Removing personal apps

Done. This is what went.

| Where | Remove |
| --- | --- |
| Backend | `sandbox/`, `chat/programs.go`, `chat/app_editor.go`, the `personal-apps` skill, `deploy/programs.md`, the eval `double-app` with its manifest check in `scenario.go`, the `personal-apps` line in `double-report`, `Scope.Program` and its gateway checks, the worker lane, its metrics, the first sentence of `save_document` |
| Dependencies | `monty-go`, `wazero`, `go-pdf/fpdf`, and the 1 MB `qjs.wasm` |
| Contract | `run_program`, `preview_program`, `app_option`, `appPreview`, `workspace.programs`, and on documents `program`, `pinnedApp`, `appAlerts`, `interactive` |
| Web | `programs.js`, `artifact.html` with its policy in `console.go` and `vite.config.ts`, the Apps filter, pinned apps in the sidebar, Background tools in Activity |
| Apple | `ArtifactRuntime.swift`. Its `InspectorDocument` only passed ordinary documents on to `DocumentButton`. The preview in `DocumentEditor`, pinned apps in `Topics` |
| Website | The app sections of `artifacts.md`. Keep the redirects in `legacy.json` pointing at a heading that exists |

That is about 2,100 lines. Documents, tables, **Explore table** and linked apps (`AppCatalog`) stay. They only share the name.

**What the owner loses:** interactive tools, scheduled scripts, and generated Word, Excel and PowerPoint files. Documents still download as Markdown, and the Apple apps still save them as PDF.

**Data:** a saved app becomes an ordinary document that shows its source and is not offered for updates. [Migration 166](../../migrations/166.sql) takes the programs out of the `content_files` and `knowledge_edges` views, then drops the table and the three columns on `chat_documents`.

**Trap:** `content.Collect` only cleans folders of kinds it knows. Keep `content.Program` for one release after the migration so its files are deleted, then remove it.

## Order

Each step ships alone and leaves the apps working.

1. **Remove personal apps.**
2. **Widgets.** The `widget` package, `ToolResult`, storage, contract and both renderers, with today's cards moved over. No new content. `widget` replaces `panel` at once. An Apple build from before shows only the text of a reply.
3. **Connector widgets.** One small backend change each.
4. **Remove `connector_write`** and `ask_permission`. Close what is still open and keep old outcomes readable.
5. **Prompts.** The derived list, `prompt.get`, one way to decide and one view per client. They replace `requests` and the review routes. An Apple build from before cannot open a workspace without `requests`, so ship both apps together.

## How to tell it works

- Step 3 changes no file in either client.
- Vectors cover each block, an unknown block, an unknown prompt kind, an `http` link, a hidden direction character, and coordinates out of range, an all-day event, a gap in a sensor, a due date in New York and an unknown value inside a known block.
- A foreign MCP server that returns `widgets` or `card` in its result gets plain text.
- Erasing a message removes its widget. A login code in mail never reaches one, also when the model may read codes.
- Every old panel in a copy of the real database converts without losing a field.
- A lost reply to a decision followed by the same command sends one email, not two.
- Evals: `weather-asked`, `weather-umbrella`, `route-asked` and `status-one` keep their scores. Add one question per new connector that should show a widget and one that should not.
- Existing approval tests on both clients pass against the new prompt view, above all: closing decides nothing, two clicks send one decision, an expired request cannot be approved.

## Left out

- **Buttons that change something.** A later `propose` action could let a widget offer "Mark done". The server would keep the call and open a normal approval. Add it when a widget needs it.
- **Buttons that ask Pip**, such as "by bike". Speaking or typing does this now.
- **Several widgets in one reply.** Today a reply has one. Change it when an answer needs two.
- **Live updates for every connector.** See Storage.
- **Widgets in briefs and notifications.** `summary` and `text` make it possible.
- **A layout language.** No columns, nesting or styling. When two blocks are not enough, the answer is probably a document.

## Settled by the owner

- **The contract stays at v1.** A field may go once two releases of the server and the web app have worked without it. Since 29 December, see [decision 22](22-web-container.md#versions). Before, fields could go at once.
- **The designs** for web, iPhone, Mac and calls were approved on 27 December 2026.
- **PDF and Office files** went with personal apps. `sandbox/exports.go` was not kept.
- **`connector_write` went** in step 4, with the drafts that depend on it: follow-up mail after 48 hours, "Review for sending" on a booking, and comments suggested by background checks. As far as the code shows, no linked account can use them. Rebuild the follow-up on gateway reviews if it is missed. One part was still in use: two dates mentioned in chat created a draft. It became a question.

## Review

GPT-6.3 reviewed the API and the mockups separately on 27 December 2026. It confirmed the separation of widgets and prompts, the small set of blocks and the special forecast and train layouts. It changed the migration, the readable life of an approval, the decision contract, link rules, mail redaction and the compatibility plan, and it removed general live updates and several widgets per reply. In the mockups it changed the sender address, unknown outcomes, contrast, multiple choice and narrow layouts.
