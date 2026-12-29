package gateway

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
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
	// Version covers what no fact shows. The later sighting explains it in note.
	Version string `json:"version,omitempty"`
	note    string
	gone    bool
	// etag closes the gap between the second look and the write.
	etag  string
	event eventContext
	file  string
}

func (s *sighting) fact(label, value string) {
	s.Facts = append(s.Facts, connector.ApprovalField{Label: label, Value: clip(strings.Join(strings.Fields(value), " "), 200)})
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
		if value != f.Value {
			out = append(out, f.Label+": "+cmp.Or(clip(f.Value, 200), "none")+" → "+cmp.Or(clip(value, 200), "none"))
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
// has no subject the gateway can read. Caller must not hold c.mu.
func (c *Service) look(ctx context.Context, t target, p policy, q turn.ToolQuery) (*sighting, error) {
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
			return c.lookMail(ctx, t, p, q.Tool, a, reader)
		case "calendar":
			return c.lookEvent(ctx, t, p, q, a, reader)
		}
		return lookFile(ctx, t, p, q.Tool, a, reader)
	case "slack":
		return c.lookSlack(ctx, t, p, q)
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

func (c *Service) lookMail(ctx context.Context, t target, p policy, tool string, a googleArgs, reader func() (googleReader, error)) (*sighting, error) {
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
		var thread struct {
			Messages []struct {
				apiMail
				At string `json:"internalDate"`
			} `json:"messages"`
		}
		err = g.get(ctx, "threads/"+a.str("threadId"), url.Values{"format": {"metadata"}, "metadataHeaders": {"From"}, "fields": {"messages(id,labelIds,internalDate,payload(headers))"}}, &thread)
		for _, m := range thread.Messages {
			if slices.Contains(m.Labels, "DRAFT") {
				continue
			}
			who := "Someone"
			if from, e := mail.ParseAddress(m.envelope(false)["from"]); e == nil {
				who = cmp.Or(from.Name, from.Address)
			}
			if slices.Contains(m.Labels, "SENT") {
				who = "You"
			}
			ms, _ := strconv.ParseInt(m.At, 10, 64)
			s.Version, s.note = m.ID, clip(who, 80)+" wrote in this conversation "+c.moment(time.UnixMilli(ms))+"."
		}
		if err == nil && s.Version == "" {
			err = errGmailMissing
		}
	case tool == "update_draft":
		var draft struct {
			Message gmailRef `json:"message"`
		}
		err = g.get(ctx, "drafts/"+a.str("draftId"), url.Values{"format": {"minimal"}, "fields": {"message(id)"}}, &draft)
		s.Version, s.note = draft.Message.ID, "The draft was edited in Gmail."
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
	s := &sighting{etag: e.ETag}
	if tell {
		s.event = e.eventContext
	}
	s.fact("Meeting", e.Title)
	s.fact("When", e.when(c.Zone))
	switch q.Tool {
	case "respond_to_event":
		// Answers of other guests change the event all the time and say nothing
		// about this one.
		s.fact("Your reply", map[string]string{"accepted": "Accepted", "declined": "Declined", "tentative": "Maybe"}[e.self().Response])
	case "update_event":
		s.fact("Location", e.Location)
		s.Version, s.note = digest(e.Description), "The description of the meeting was edited."
	}
	return s, nil
}

func lookFile(ctx context.Context, t target, p policy, tool string, a googleArgs, reader func() (googleReader, error)) (*sighting, error) {
	path, fields, needs := "", "name,trashed,modifiedTime", "get_file_metadata"
	switch tool {
	case "update_file", "upload_file_revision", "trash_file", "share_file", "copy_file":
	case "add_comment_reply", "resolve_comment_thread":
		path, fields, needs = "/comments/"+a.str("commentId"), "modifiedTime", "list_file_comments"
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
	s := &sighting{}
	if path != "" {
		s.Version, s.note = file.Edited, "Someone replied to this comment or edited it."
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
func (c *Service) lookSlack(ctx context.Context, t target, p policy, q turn.ToolQuery) (*sighting, error) {
	if q.Tool != "slack_send_message" {
		return nil, nil
	}
	a, err := slackArgs(q.Tool, q.Arguments)
	if err != nil {
		return nil, err
	}
	thread, direct := a["thread_ts"], strings.HasPrefix(a["channel_id"], "D")
	needs := map[bool]string{true: "slack_read_thread", false: "slack_read_channel"}[thread != ""]
	if look, _ := readableBy(t, p, needs); !look || thread == "" && !direct {
		return nil, nil
	}
	if !c.current(t, p.Rev) {
		return nil, errDenied
	}
	client := slack.New(t.Token, slack.OptionHTTPClient(noRedirect))
	params := slack.GetConversationHistoryParameters{ChannelID: a["channel_id"], Limit: 1}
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
		return &sighting{Version: "empty", note: "The conversation was deleted in Slack."}, nil
	}
	last := cmp.Or(rows[0].LatestReply, rows[0].Timestamp)
	seconds, _, _ := strings.Cut(last, ".")
	at, _ := strconv.ParseInt(seconds, 10, 64)
	return &sighting{Version: last, note: "There is a newer message in this conversation, from " + strings.TrimPrefix(c.moment(time.Unix(at, 0)), "at ") + "."}, nil
}

func (c *Service) moment(at time.Time) string {
	at = at.In(c.zone())
	if now := time.Now().In(c.zone()); at.Year() == now.Year() && at.YearDay() == now.YearDay() {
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
	now, err := c.look(ctx, t, p, v.Query)
	if err != nil {
		return "", "", err
	}
	if now == nil {
		return "", "", errDenied
	}
	return cmp.Or(now.etag, v.etag), v.Seen.changes(v.Card.Fields, *now), nil
}
