package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/turn"
)

// sighting is what the gateway itself read about the subject of a request. It
// looks once when Pip asks and again when the owner approves. If the two
// differ, nothing runs and the owner reads what changed.
type sighting struct {
	// Facts are compared one by one and named to the owner.
	Facts []connector.ApprovalField `json:"facts,omitempty"`
	// Card means that the fields of the card are the facts.
	Card bool `json:"card,omitzero"`
	// Hidden are digests of what is too long or too private to repeat, by name.
	Hidden map[string]string `json:"hidden,omitempty"`
	// Version covers what no fact shows. The later sighting explains it in note.
	Version string `json:"version,omitempty"`
	note    string
	gone    bool
	// etag closes the gap between the second look and the write.
	etag string
	ends time.Time
	// from and to are the time of an event as Google has it.
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
	// mine means that this account made the last edit of a file.
	mine bool
	// head is the revision of what is in a file. A new name keeps it. Google's
	// own documents have none.
	head  string
	event eventContext
	file  string
	// Who already takes part, for the warnings.
	people []string
	unread bool // A header with more of them could not be read.
	// read means that the gateway saw what the request is about, not only the
	// account it uses. Without that nobody would notice a change.
	read bool
	// guests are the other people of an event.
	guests int
	// removes is what an edit takes away from a draft.
	removes string
}

const (
	removesField = "Removes"
	unreadDraft  = "Any files, other recipients, formatting and links, and its place in a conversation. The draft could not be read."
)

func (s *sighting) fact(label, value string) {
	s.Facts = append(s.Facts, connector.ApprovalField{Label: label, Value: strings.Join(strings.Fields(value), " ")})
}

// name is the first fact, which for a file is what it is called.
func (s *sighting) name() string {
	if s == nil || len(s.Facts) == 0 {
		return ""
	}
	return s.Facts[0].Value
}

func (s *sighting) hide(name, value string) {
	if s.Hidden == nil {
		s.Hidden = map[string]string{}
	}
	s.Hidden[name] = digest(value)
}

// changes says in words what is different now, or nothing.
func (s sighting) changes(shown []connector.ApprovalField, now sighting) string {
	if now.gone {
		return now.note
	}
	before := s.Facts
	if s.Card {
		before = shown
	}
	var out []string
	for _, f := range before {
		i := slices.IndexFunc(now.Facts, func(x connector.ApprovalField) bool { return x.Label == f.Label })
		value := ""
		if i >= 0 {
			value = now.Facts[i].Value
		}
		if value == f.Value {
			continue
		}
		if clip(value, 200) == clip(f.Value, 200) {
			out = append(out, f.Label+": the end of it changed")
			continue
		}
		out = append(out, f.Label+": "+cmp.Or(clip(f.Value, 200), "none")+" → "+cmp.Or(clip(value, 200), "none"))
	}
	for _, name := range slices.Sorted(maps.Keys(s.Hidden)) {
		if s.Hidden[name] != now.Hidden[name] {
			out = append(out, "The "+name+" changed.")
		}
	}
	if len(out) == 0 && s.Version != now.Version {
		out = append(out, now.note)
	}
	return strings.Join(out, "\n")
}

// readableBy reports whether the owner lets this account be read at all, and
// whether Pip may know the answer. What Pip has to ask for stays on the card.
func readableBy(t target, p policy, tool string) (look, tell bool) {
	r, ok := permitted(t, p, turn.ToolQuery{Tool: tool}, false)
	return ok, ok && r.Mode == "allow"
}

// look reads the subject of a change. Nothing means that this kind of request
// has no subject the gateway can read. own are the versions this gateway wrote
// in the same decision. They are left out, so that everything else shows.
// Caller must not hold c.mu.
func (c *Service) look(ctx context.Context, t target, p policy, q turn.ToolQuery, own []string) (*sighting, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	switch t.Service {
	case "gmail", "calendar", "drive":
		a, err := parseGoogle(t.Service, q.Tool, q.Arguments)
		if err != nil {
			return nil, err
		}
		reader := func() (googleReader, error) {
			token, err := c.accountToken(ctx, t)
			return googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }}, err
		}
		switch t.Service {
		case "gmail":
			return c.lookMail(ctx, t, p, q.Tool, a, own, reader)
		case "calendar":
			return c.lookEvent(ctx, t, p, q, a, reader)
		}
		return lookFile(ctx, t, p, q.Tool, a, own, reader)
	case "slack":
		return c.lookSlack(ctx, t, p, q, own)
	case "discord":
		var a struct {
			Channel string `json:"channelId"`
		}
		c.mu.Lock()
		link := c.discordLinks[t.ID]
		c.mu.Unlock()
		if link == nil || json.Unmarshal([]byte(q.Arguments), &a) != nil {
			return nil, errDenied
		}
		ch, ok := link.client.Destination(a.Channel)
		if !ok {
			return &sighting{gone: true, note: "The channel is no longer available."}, nil
		}
		s := &sighting{}
		s.fact("Channel", ch.Name)
		return s, nil
	case home.ID:
		if changesHome(t, q) {
			change, err := c.prepareHome(ctx, t, q)
			return &sighting{Card: true, Facts: change.Fields, Version: change.State, note: "Something else about it changed in Home Assistant."}, err
		}
		if q.Tool != agenttools.HomeControl {
			return nil, nil
		}
		c.mu.Lock()
		device, err := c.proposeHome(t, q)
		c.mu.Unlock()
		s := &sighting{}
		s.fact("State", device.State)
		return s, err
	}
	return nil, nil
}

func (c *Service) lookMail(ctx context.Context, t target, p policy, tool string, a googleArgs, own []string, reader func() (googleReader, error)) (*sighting, error) {
	if editableField(t.Service, tool) == "" {
		return nil, nil
	}
	g, err := reader()
	if err != nil {
		return nil, err
	}
	s := &sighting{}
	address, err := g.address(ctx, t.Service)
	if err != nil {
		return nil, err
	}
	s.fact("From", address)
	switch look, _ := readableBy(t, p, "search_threads"); {
	case tool == "reply" && look:
		s.read = true
		var thread struct {
			Messages []struct {
				apiMail
				At string `json:"internalDate"`
			} `json:"messages"`
		}
		err = g.get(ctx, "threads/"+a.str("threadId"), url.Values{"format": {"metadata"}, "metadataHeaders": {"From", "To", "Cc", "Reply-To"}, "fields": {"messages(id,labelIds,internalDate,payload(headers))"}}, &thread)
		for _, m := range thread.Messages {
			if slices.Contains(m.Labels, "DRAFT") || slices.Contains(own, m.ID) {
				continue
			}
			people, all := m.people()
			s.people, s.unread = append(s.people, people...), s.unread || !all
			who := "Someone"
			if from, e := mail.ParseAddress(m.envelope(false)["from"]); e == nil {
				who = cmp.Or(from.Name, from.Address)
			}
			if slices.Contains(m.Labels, "SENT") {
				who = "You"
			}
			ms, _ := strconv.ParseInt(m.At, 10, 64)
			s.Version, s.note = m.ID, clip(who, 80)+" wrote in this conversation "+moment(time.UnixMilli(ms).In(c.zone()))+"."
		}
		if err == nil && s.Version == "" {
			err = errGmailMissing
		}
	case tool == "update_draft":
		var draft struct {
			Message apiMail `json:"message"`
		}
		err = g.get(ctx, "drafts/"+a.str("draftId"), url.Values{"format": {"minimal"}, "fields": {"message(id)"}}, &draft)
		s.Version, s.note, s.removes = draft.Message.ID, "The draft was edited in Gmail.", unreadDraft
		if look, _ := readableBy(t, p, "get_draft"); look && err == nil && g.get(ctx, "drafts/"+a.str("draftId"), url.Values{"format": {"full"}, "fields": {"message(payload)"}}, &draft) == nil {
			s.removes = draft.Message.removes(a.str("to"))
		}
	}
	if errors.Is(err, errGmailMissing) {
		what := map[bool]string{true: "The conversation", false: "The draft"}[tool == "reply"]
		return &sighting{gone: true, note: what + " no longer exists."}, nil
	}
	return s, err
}

func (c *Service) lookEvent(ctx context.Context, t target, p policy, q turn.ToolQuery, a googleArgs, reader func() (googleReader, error)) (*sighting, error) {
	switch q.Tool {
	case proposeTime:
		d, err := c.prepareProposal(ctx, t, p, q)
		if _, ok := errors.AsType[noProposal](err); ok {
			return &sighting{gone: true, note: "The meeting changed, so this proposal no longer fits."}, nil
		}
		return &sighting{Card: true, Facts: d.card.Fields, Version: d.version, note: "The meeting was updated."}, err
	case "create_event":
		times, _, err := calendarTimes(a, c.Zone)
		return &sighting{ends: times["start"]}, err
	case "update_event", "respond_to_event", "delete_event":
	default:
		return nil, nil
	}
	look, tell := readableBy(t, p, "list_events")
	if !look {
		return nil, nil
	}
	events, err := calendarEvents(a)
	if err != nil {
		return nil, err
	}
	g, err := reader()
	if err != nil {
		return nil, err
	}
	var e struct {
		invite
		Location    string `json:"location"`
		Description string `json:"description"`
	}
	err = g.read(ctx, events+"/"+a.str("eventId"), url.Values{"fields": {"id,etag,status,summary,start,end,location,description,attendees(self,email,responseStatus)"}}, &e)
	if errors.Is(err, errGmailMissing) || err == nil && e.Status == "cancelled" {
		return &sighting{gone: true, note: "The meeting was cancelled or deleted."}, nil
	}
	if err != nil {
		return nil, err
	}
	times, _, err := calendarTimes(a, c.Zone)
	if err != nil {
		return nil, err
	}
	s := &sighting{etag: e.ETag, ends: e.ends(q.Tool, time.Now(), times["start"], c.zone())}
	s.From, s.To = e.span(c.zone())
	if tell {
		s.event = e.eventContext
	}
	var guests []string
	for _, a := range e.Attendees {
		if !a.Self {
			guests = append(guests, strings.ToLower(a.Email))
		}
	}
	slices.Sort(guests)
	s.guests = len(guests)
	s.fact("Meeting", e.Title)
	s.fact("When", e.when(c.Zone))
	// Answers of other guests change the event all the time and say nothing
	// about this request. Who they are does, if all of them hear about it.
	if q.Tool != "respond_to_event" || a.str("comment") != "" {
		s.fact("Guests", strconv.Itoa(s.guests))
		s.hide("guest list", strings.Join(guests, "\n"))
	}
	if q.Tool == "respond_to_event" {
		s.fact("Your reply", map[string]string{"accepted": "Accepted", "declined": "Declined", "tentative": "Maybe"}[e.self().Response])
	} else {
		s.fact("Location", e.Location)
		s.hide("description", e.Description)
	}
	return s, nil
}

func lookFile(ctx context.Context, t target, p policy, tool string, a googleArgs, own []string, reader func() (googleReader, error)) (*sighting, error) {
	path, fields, needs := "", "name,trashed,modifiedTime,headRevisionId,lastModifyingUser(me)", "get_file_metadata"
	switch tool {
	case "update_file", "upload_file_revision", "trash_file", "share_file", "copy_file":
	case "add_comment_reply", "resolve_comment_thread":
		path, fields, needs = "/comments/"+a.str("commentId"), "content,replies(id,content)", "list_file_comments"
	default:
		return nil, nil
	}
	look, tell := readableBy(t, p, needs)
	if !look {
		return nil, nil
	}
	g, err := reader()
	if err != nil {
		return nil, err
	}
	var file struct {
		Name    string `json:"name"`
		Trashed bool   `json:"trashed"`
		Edited  string `json:"modifiedTime"`
		Head    string `json:"headRevisionId"`
		By      struct {
			Me bool `json:"me"`
		} `json:"lastModifyingUser"`
		Text    string `json:"content"`
		Replies []struct {
			ID   string `json:"id"`
			Text string `json:"content"`
		} `json:"replies"`
	}
	params := url.Values{"fields": {fields}}
	if path == "" {
		params.Set("supportsAllDrives", "true")
	}
	err = g.read(ctx, driveBase+"files/"+a.str("fileId")+path, params, &file)
	if errors.Is(err, errGmailMissing) || err == nil && file.Trashed {
		return &sighting{gone: true, note: "It was deleted in Google Drive."}, nil
	}
	if err != nil {
		return nil, err
	}
	s := &sighting{mine: file.By.Me, head: file.Head}
	if path != "" {
		var text strings.Builder
		text.WriteString(file.Text)
		for _, r := range file.Replies {
			if !slices.Contains(own, r.ID) {
				text.WriteString("\n" + r.ID + "\n" + r.Text)
			}
		}
		s.Version, s.note = digest(text.String()), "Someone replied to this comment or edited it."
		return s, nil
	}
	s.fact("File", file.Name)
	if tell {
		s.file = file.Name
	}
	// A new name leaves the text alone. Everything else depends on what is in it.
	if tool != "update_file" {
		s.Version, s.note = file.Edited, "The file was edited."
	}
	return s, nil
}

// lookSlack notices newer messages where the request answers something. A
// message to a whole channel answers nobody, and channels always move on.
func (c *Service) lookSlack(ctx context.Context, t target, p policy, q turn.ToolQuery, own []string) (*sighting, error) {
	if q.Tool != "slack_send_message" {
		return nil, nil
	}
	a, err := slackArgs(q.Tool, q.Arguments)
	if err != nil {
		return nil, err
	}
	thread, direct := a["thread_ts"], strings.HasPrefix(a["channel_id"], "D")
	needs := map[bool]string{true: "slack_read_thread", false: "slack_read_channel"}[thread != ""]
	if thread == "" && !direct {
		return &sighting{}, nil
	}
	if look, _ := readableBy(t, p, needs); !look {
		return nil, nil
	}
	if !c.current(t, p.Rev) {
		return nil, errDenied
	}
	client := slack.New(t.Token, slack.OptionHTTPClient(noRedirect))
	params := slack.GetConversationHistoryParameters{ChannelID: a["channel_id"], Limit: 1}
	if len(own) > 0 {
		// The first entry is where the conversation ended when Pip asked.
		params.Oldest, params.Limit = own[0], 8
	}
	var page *slack.GetConversationHistoryResponse
	if thread != "" {
		// The first row is the start of the thread and names its latest reply.
		page, err = client.GetConversationRepliesContext(ctx, &slack.GetConversationRepliesParameters{GetConversationHistoryParameters: params, Timestamp: thread})
	} else {
		page, err = client.GetConversationHistoryContext(ctx, &params)
	}
	if err != nil {
		return nil, slackToolError(err)
	}
	rows := page.Messages
	if len(rows) == 0 {
		return &sighting{read: true, Version: "empty", note: "The conversation was deleted in Slack."}, nil
	}
	last := cmp.Or(rows[0].LatestReply, rows[0].Timestamp)
	if len(own) > 0 {
		last = own[0]
		for _, m := range rows {
			if m.Timestamp > last && !slices.Contains(own, m.Timestamp) {
				last = m.Timestamp
			}
		}
	}
	seconds, _, _ := strings.Cut(last, ".")
	at, _ := strconv.ParseInt(seconds, 10, 64)
	return &sighting{read: true, Version: last, note: "There is a newer message in this conversation, from " + strings.TrimPrefix(moment(time.Unix(at, 0).In(c.zone())), "at ") + "."}, nil
}

func moment(at time.Time) string {
	if now := time.Now().In(at.Location()); at.Year() == now.Year() && at.YearDay() == now.YearDay() {
		return at.Format("at 15:04")
	}
	return at.Format("on 2 Jan at 15:04")
}

// recheck looks at the subject again right before an approved request runs.
// An error means that nobody could look, so nothing may run either.
func (c *Service) recheck(ctx context.Context, t target, p policy, v *review) (etag, changes string, err error) {
	// Requests from before this check carry only the version they saw.
	if v.Seen == nil {
		return v.etag, "", nil
	}
	now, err := c.look(ctx, t, p, v.Query, v.own)
	if err != nil {
		return "", "", err
	}
	if now == nil {
		return "", "", errDenied
	}
	changes = v.Seen.changes(v.Card.Fields, *now)
	if changes == "" && now.removes != "" && v.Card.Fields[0].Label != removesField {
		// The card is from before the gateway looked for this.
		changes = removesField + ": " + now.removes
	}
	return cmp.Or(now.etag, v.etag), changes, nil
}

// span is when an event starts and ends. An all-day event starts at midnight.
func (e eventContext) span(zone *time.Location) (from, to time.Time) {
	read := func(at, day string) time.Time {
		if v, err := time.Parse(time.RFC3339, at); err == nil {
			return v
		}
		v, _ := time.ParseInLocation(time.DateOnly, day, zone)
		return v
	}
	return read(e.Start.DateTime, e.Start.Date), read(e.End.DateTime, e.End.Date)
}

// subject names what a request is about, so that two requests about the same
// thing can be told. New mail and new files have none.
func subject(q turn.ToolQuery) string {
	var a struct {
		Thread  string `json:"threadId"`
		Draft   string `json:"draftId"`
		Event   string `json:"eventId"`
		File    string `json:"fileId"`
		Comment string `json:"commentId"`
		Channel string `json:"channel_id"`
		Reply   string `json:"thread_ts"`
	}
	if json.Unmarshal([]byte(q.Arguments), &a) != nil {
		return ""
	}
	switch {
	case a.Event != "":
		return "event/" + a.Event
	case a.Comment != "":
		return "comment/" + a.Comment
	case a.File != "":
		return "file/" + a.File
	case a.Draft != "":
		return "draft/" + a.Draft
	case a.Thread != "":
		return "mail/" + a.Thread
	case a.Channel != "":
		return "chat/" + a.Channel + "/" + a.Reply
	}
	return ""
}

// follows reports whether o is about the same thing as v and still has to run.
// What a card shows line by line has to be reviewed again.
func (o *review) follows(v *review) bool {
	return o.State == "running" && o.Seen != nil && !o.Seen.Card && subject(o.Query) != "" && subject(o.Query) == subject(v.Query)
}

// untouched is the subject of o as it is now, or nothing if somebody changed it.
func (c *Service) untouched(ctx context.Context, o *review) *sighting {
	now := c.sight(ctx, o)
	if now == nil || o.Seen.changes(o.Card.Fields, *now) != "" {
		return nil
	}
	return now
}

// wrote tells o what v just changed, so that it does not take this for a
// change by someone else. It names exactly the own write. If that is not
// possible, o keeps its sighting and does not run. before is how a file was
// right before the write. Other services need none.
func (c *Service) wrote(ctx context.Context, v, o *review, before *sighting) {
	var out struct {
		ID      string   `json:"id"`
		Name    string   `json:"name"`
		Edited  string   `json:"modifiedTime"`
		Head    string   `json:"headRevisionId"`
		Sent    string   `json:"message_ts"`
		Message gmailRef `json:"message"`
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if json.Unmarshal([]byte(v.result), &out) != nil {
		return
	}
	seen := *o.Seen
	switch v.Service {
	case "gmail":
		if v.Query.Tool == "update_draft" {
			seen.Version = out.Message.ID
			break
		}
		o.own = append(o.own, out.ID)
	case "slack":
		if len(o.own) == 0 {
			o.own = []string{seen.Version}
		}
		o.own = append(o.own, out.Sent)
	case "drive":
		if "file/"+out.ID != subject(v.Query) {
			// A comment, or a copy that left the file alone.
			o.own = append(o.own, out.ID)
			break
		}
		// Someone else can be faster by a moment. A new name must not hide
		// their text, and a new text must not hide their name.
		var a googleArgs
		_ = json.Unmarshal([]byte(v.Query.Arguments), &a)
		expected := sighting{}
		expected.fact("File", cmp.Or(a.str("title"), before.name()))
		seen.Facts = nil
		seen.fact("File", out.Name)
		if expected.name() != seen.name() || v.Query.Tool != "upload_file_revision" && out.Head != before.head {
			return
		}
		if seen.Version != "" && out.Edited != "" {
			seen.Version = out.Edited
		}
	case "calendar", "docs", "sheets", "slides":
		c.mu.Unlock()
		now := c.sight(ctx, o)
		c.mu.Lock()
		if now == nil || now.gone {
			return
		}
		if v.Service == "calendar" {
			expected := seen.edited(v.Query, *now, c.Zone)
			if expected.changes(nil, *now) != "" {
				return
			}
		} else if !now.mine {
			// Docs and Slides refuse a write on another text than Pip read.
			// Sheets compares only the edited cells, so an edit of other cells
			// right before the write passes for an own one.
			return
		}
		seen = *now
	}
	o.Seen = &seen
}

// edited is what an event looks like after an own edit and nothing else.
func (s sighting) edited(q turn.ToolQuery, now sighting, zone string) sighting {
	var a googleArgs
	if q.Tool != "update_event" || json.Unmarshal([]byte(q.Arguments), &a) != nil {
		return s
	}
	times, _, err := calendarTimes(a, zone)
	if err != nil {
		return s
	}
	s.Facts, s.Hidden = slices.Clone(s.Facts), maps.Clone(s.Hidden)
	var next sighting
	for i, f := range s.Facts {
		key := map[string]string{"Meeting": "summary", "Location": "location"}[f.Label]
		if value, ok := a[key].(string); ok && key != "" {
			next.Facts = nil
			next.fact(f.Label, value)
			s.Facts[i] = next.Facts[0]
		}
		if at := slices.IndexFunc(now.Facts, func(x connector.ApprovalField) bool { return x.Label == "When" }); f.Label == "When" && at >= 0 {
			from, to := cmp.Or(times["start"], s.From), cmp.Or(times["end"], s.To)
			if now.From.Equal(from) && now.To.Equal(to) {
				s.Facts[i] = now.Facts[at]
			}
		}
	}
	if value, ok := a["description"].(string); ok && s.Hidden != nil {
		s.hide("description", value)
	}
	return s
}

func (c *Service) sight(ctx context.Context, v *review) *sighting {
	c.mu.Lock()
	t, p, _, ok := c.reviewAccess(v)
	c.mu.Unlock()
	if !ok {
		return nil
	}
	now, err := c.look(ctx, t, p, v.Query, v.own)
	if err != nil {
		return nil
	}
	return now
}
