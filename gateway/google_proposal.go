package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

// The Calendar API has no call for "Propose a new time". Calendars exchange
// such a proposal by mail, as an iTIP COUNTER (RFC 5546, 3.2.7), so it leaves
// through the Gmail account that was invited. Nothing in a calendar changes
// until the organizer accepts.
const proposeTime = "propose_new_time"

// noProposal says why a proposal cannot work. The model reads it.
type noProposal string

func (e noProposal) Error() string { return string(e) }

// errNotSent is an explicit refusal by Gmail, never a missing answer.
var errNotSent = errors.New("message refused by Gmail")

const otherWays = " Tell the owner why and offer respond_to_event as tentative with the time in comment, which every guest can read, or an email to the organizer. Do not decline for this."

func refused(reason, review string) (string, error) {
	out := map[string]string{"state": "refused", "error": reason}
	if review != "" {
		out["reviewId"] = review
	}
	return encode(out)
}

type guest struct {
	Email    string `json:"email"`
	Name     string `json:"displayName"`
	Self     bool   `json:"self"`
	Response string `json:"responseStatus"`
}
type invite struct {
	eventContext
	Status       string   `json:"status"`
	Type         string   `json:"eventType"`
	Transparency string   `json:"transparency"`
	UID          string   `json:"iCalUID"`
	Sequence     int      `json:"sequence"`
	Series       string   `json:"recurringEventId"`
	Recurrence   []string `json:"recurrence"`
	Original     struct {
		DateTime string `json:"dateTime"`
	} `json:"originalStartTime"`
	Organizer guest   `json:"organizer"`
	Attendees []guest `json:"attendees"`
}

func (e invite) self() guest {
	i := slices.IndexFunc(e.Attendees, func(g guest) bool { return g.Self })
	if i < 0 {
		return guest{}
	}
	return e.Attendees[i]
}

// proposal is one counter-proposal as the owner reviews it. Its version covers
// all they saw, so the mail only leaves while every line is still true.
type proposal struct {
	card               connector.ApprovalCard
	version            string
	sender             target
	policy             policy
	event              invite
	occurrence         time.Time
	from, to           time.Time
	start, end         time.Time
	note, title, plain string
}

func (d proposal) repeats(v *review) bool {
	same, _, _ := strings.Cut(d.version, "/")
	return same != "" && strings.HasPrefix(v.etag, same+"/") && slices.Contains([]string{"pending", "running", "completed", "unconfirmed"}, v.State)
}

func (c *Service) prepareProposal(ctx context.Context, t target, p policy, q turn.ToolQuery) (proposal, error) {
	var d proposal
	a, err := parseGoogle(t.Service, q.Tool, q.Arguments)
	if err != nil {
		return d, errGoogleArguments
	}
	events, err := calendarEvents(a)
	if err != nil {
		return d, err
	}
	times, _, err := calendarTimes(a, c.Zone)
	if err != nil {
		return d, err
	}
	token, err := c.accountToken(ctx, t)
	if err != nil {
		return d, err
	}
	g := googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }}
	fields := "id,status,eventType,summary,start,end,iCalUID,sequence,recurringEventId,recurrence,originalStartTime,organizer(email,displayName,self),attendees(email,displayName,self,responseStatus)"
	if err := g.read(ctx, events+"/"+a.str("eventId"), url.Values{"fields": {fields}}, &d.event); err != nil {
		return d, err
	}
	d.note, d.start, d.end = strings.TrimSpace(a.str("message")), times["start"], times["end"]
	if err := d.check(time.Now()); err != nil {
		return d, err
	}
	me := d.event.self()
	var ok bool
	if d.sender, d.policy, ok = c.mailFor(ctx, me.Email); !ok {
		return d, noProposal("No linked Gmail account may send mail as the invited address. The owner can link that account or allow it to send mail in Settings." + otherWays)
	}
	c.describe(&d, me, g.overlaps(ctx, d.event.ID, d.start, d.end, c.zone()))
	return d, nil
}

// check refuses what the organizer's calendar would not take or could misread.
// Google offers no proposals for all-day events or more than 200 guests, and
// Outlook none for a whole series.
func (d *proposal) check(now time.Time) error {
	e := d.event
	switch {
	case e.Status == "cancelled":
		return noProposal("This meeting is cancelled.")
	case e.Organizer.Self:
		return noProposal("The owner organizes this meeting. Move it with update_event.")
	case !mailAddress(e.self().Email):
		return noProposal("The owner is not on the guest list of this event, so the organizer’s calendar would ignore a proposal." + otherWays)
	case e.Start.DateTime == "":
		return noProposal("Calendars take no proposals for all-day events." + otherWays)
	case e.Series == "" && len(e.Recurrence) > 0:
		return noProposal("This is a whole series. A proposal works for one occurrence. Ask which one and use its ID from list_events. For the series offer an email to the organizer.")
	case len(e.Attendees) > 200:
		return noProposal("Google takes no proposals for more than 200 guests." + otherWays)
	case !mailAddress(e.Organizer.Email) || strings.HasSuffix(strings.ToLower(e.Organizer.Email), "calendar.google.com"):
		return noProposal("The organizer is a shared calendar or unknown and cannot receive mail." + otherWays)
	case e.UID == "" || e.Type != "" && e.Type != "default":
		return noProposal("This kind of event takes no proposals.")
	case len(d.note) > 2000 || integration.Visible(d.note) != d.note:
		return noProposal("The message is too long or has hidden characters. Shorten or rewrite it.")
	}
	var err error
	if d.from, err = time.Parse(time.RFC3339, e.Start.DateTime); err != nil {
		return mcpclient.ErrUnavailable
	}
	if d.to, err = time.Parse(time.RFC3339, e.End.DateTime); err != nil {
		return mcpclient.ErrUnavailable
	}
	if e.Series != "" {
		if d.occurrence, err = time.Parse(time.RFC3339, e.Original.DateTime); err != nil {
			return mcpclient.ErrUnavailable
		}
	}
	if d.end.IsZero() {
		d.end = d.start.Add(d.to.Sub(d.from))
	}
	switch {
	case !d.to.After(now):
		return noProposal("This meeting is already over.")
	case !d.start.Truncate(time.Minute).Equal(d.start) || !d.end.Truncate(time.Minute).Equal(d.end):
		return noProposal("Give startTime and endTime in whole minutes.")
	case !d.start.After(now):
		return noProposal("The proposed time is in the past.")
	case d.start.Equal(d.from) && d.end.Equal(d.to):
		return noProposal("The meeting is already at that time.")
	}
	return nil
}

// overlaps lists what else the owner has at that time. The meeting itself and
// anything that does not block time is left out.
func (g googleReader) overlaps(ctx context.Context, id string, start, end time.Time, zone *time.Location) string {
	var page struct {
		Items []invite `json:"items"`
		Next  string   `json:"nextPageToken"`
	}
	// With maxAttendees Google returns only the owner's own entry.
	params := url.Values{"timeMin": {start.Format(time.RFC3339)}, "timeMax": {end.Format(time.RFC3339)}, "singleEvents": {"true"}, "orderBy": {"startTime"}, "maxResults": {"50"}, "maxAttendees": {"1"},
		"fields": {"nextPageToken,items(id,status,eventType,transparency,summary,start,end,attendees(self,responseStatus))"}}
	if err := g.read(ctx, calendarBase+"calendars/primary/events", params, &page); err != nil {
		return "Could not be checked"
	}
	var busy []string
	for _, e := range page.Items {
		if e.ID == id || e.Status == "cancelled" || e.Transparency == "transparent" || e.self().Response == "declined" || slices.Contains([]string{"workingLocation", "birthday"}, e.Type) {
			continue
		}
		busy = append(busy, cmp.Or(clip(strings.Join(strings.Fields(e.Title), " "), 80), "Untitled event")+", "+e.when(zone.String()))
	}
	switch {
	case len(busy) > 0:
		return "Overlaps with\n" + strings.Join(busy, "\n")
	case page.Next != "":
		return "Could not be checked"
	}
	return "Free at the proposed time"
}

// mailFor finds the linked Gmail account of an invited address. An organizer's
// calendar only accepts a proposal from that guest. It needs the permission to
// send mail and nothing more.
func (c *Service) mailFor(ctx context.Context, address string) (target, policy, bool) {
	c.mu.Lock()
	targets, err := c.targets()
	c.mu.Unlock()
	if err != nil {
		return target{}, policy{}, false
	}
	for _, t := range targets {
		if t.Service != "gmail" {
			continue
		}
		c.mu.Lock()
		p, err := c.policy(t)
		_, ok := permitted(t, p, turn.ToolQuery{Tool: "send_message"}, false)
		if ok && c.addresses[t.Entry.GrantID].value == "" {
			// The hour between two attempts is for scheduled checks, not for this.
			delete(c.addresses, t.Entry.GrantID)
		}
		c.mu.Unlock()
		if err != nil || !ok {
			continue
		}
		c.learnAddress(ctx, t, p)
		c.mu.Lock()
		same := strings.EqualFold(c.addresses[t.Entry.GrantID].value, address)
		c.mu.Unlock()
		if same {
			return t, p, true
		}
	}
	return target{}, policy{}, false
}

// describe writes the mail and the card that shows all of it.
func (c *Service) describe(d *proposal, me guest, calendar string) {
	e, zone := d.event, c.zone()
	when := func(from, to time.Time) string { return span(from, to, zone) + " (" + zone.String() + ")" }
	d.title = cmp.Or(clip(strings.Join(strings.Fields(e.Title), " "), 200), "Untitled event")
	d.plain = "I would like to propose a new time for “" + d.title + "”.\n\nCurrent: " + when(d.from, d.to) + "\nProposed: " + when(d.start, d.end) + "\n"
	if d.note != "" {
		d.plain += "\n" + d.note + "\n"
	}
	d.plain += "\nIf your calendar shows this as a proposal, you can accept it there. Otherwise please move the meeting or reply to this email."
	card := connector.ApprovalCard{Version: 1, Kind: "calendar", Title: "Propose a new time", Confirm: "Send proposal", Reject: "Don’t send",
		Effect: "Only the organizer gets this email, with the proposal for their calendar attached. The meeting stays where it is until they accept."}
	card.Add("Meeting", d.title)
	if e.Series != "" {
		card.Add("Applies to", "Only the occurrence planned for "+d.occurrence.In(zone).Format("Mon, 2 Jan 2006 · 15:04 MST"))
	}
	card.Add("Current time", when(d.from, d.to))
	card.Add("Proposed time", when(d.start, d.end))
	card.Add("Your calendar", calendar)
	card.Add("To", strings.TrimSpace(d.organizer()+" <"+e.Organizer.Email+">"))
	card.Add("From", me.Email)
	before := map[string]string{"accepted": "Accepted", "declined": "Declined", "tentative": "Maybe"}[me.Response]
	card.Add("Your reply", cmp.Or(before, "No reply yet")+" → Maybe in the organizer’s calendar. This does not decline the invitation.")
	card.Add("Subject", d.subject())
	card.Add("Message", d.plain)
	d.card = card
	shown, _ := encode(card)
	// The first part names the proposal, so a second one is recognized even
	// after the organizer's calendar changed the owner's reply.
	d.version = digest(fmt.Sprint(e.UID, d.occurrence.UTC(), d.start.UTC(), d.end.UTC())) + "/" + digest(fmt.Sprint(shown, e.Sequence))
}

func (d proposal) subject() string { return "Proposed new time: " + d.title }

func (d proposal) organizer() string {
	return strings.Join(strings.Fields(d.event.Organizer.Name), " ")
}

func (c *Service) sendProposal(ctx context.Context, t target, p policy, q turn.ToolQuery, approved string) (string, error) {
	d, err := c.prepareProposal(ctx, t, p, q)
	if err != nil {
		// Nothing has left yet, so this is never an unknown outcome.
		return "", fmt.Errorf("%w: %w", errEventChanged, err)
	}
	if approved == "" || d.version != approved {
		return "", errEventChanged
	}
	token, err := c.accountToken(ctx, d.sender)
	if err != nil {
		return "", errEventChanged
	}
	raw, err := d.mail(time.Now())
	if err != nil {
		return "", errEventChanged
	}
	g := googleReader{token: token, current: func() bool {
		return ctx.Err() == nil && c.current(t, p.Rev) && c.current(d.sender, d.policy.Rev)
	}}
	var sent struct {
		ID string `json:"id"`
	}
	data, err := g.request(ctx, "POST", mailBase+"messages/send", url.Values{"fields": {"id"}}, map[string]string{"raw": base64.RawURLEncoding.EncodeToString(raw)})
	switch {
	case errors.Is(err, errDenied):
		return "", errEventChanged
	case errors.Is(err, mcpclient.ErrAccessDenied), errors.Is(err, mcpclient.ErrServiceDisabled), errors.Is(err, mcpclient.ErrSignIn):
		return "", errNotSent
	case err != nil || json.Unmarshal(data, &sent) != nil || sent.ID == "":
		// The sign-in state of Gmail must not end up on the calendar account.
		return "", mcpclient.ErrUnavailable
	}
	return encode(map[string]string{"status": "sent", "note": "The organizer has the proposal. The meeting has not moved. Whether their calendar shows it as a proposal is unknown."})
}

// mail wraps the proposal the way RFC 6047 describes, with a readable text for
// a calendar that does not know proposals.
func (d proposal) mail(now time.Time) ([]byte, error) {
	var body bytes.Buffer
	parts := multipart.NewWriter(&body)
	for _, part := range []struct{ kind, text string }{
		{"text/plain; charset=UTF-8", strings.ReplaceAll(d.plain, "\n", "\r\n")},
		{"text/calendar; method=COUNTER; charset=UTF-8; component=VEVENT", d.calendar(now)},
	} {
		w, err := parts.CreatePart(textproto.MIMEHeader{"Content-Type": {part.kind}, "Content-Transfer-Encoding": {"base64"}})
		if err != nil {
			return nil, err
		}
		for line := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString([]byte(part.text))), 76) {
			if _, err := io.WriteString(w, string(line)+"\r\n"); err != nil {
				return nil, err
			}
		}
	}
	if err := parts.Close(); err != nil {
		return nil, err
	}
	head := "From: " + d.event.self().Email + "\r\nTo: " + d.event.Organizer.Email + "\r\nSubject: " + mailSubject(d.subject()) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"" + parts.Boundary() + "\"\r\n\r\n"
	return append([]byte(head), body.Bytes()...), nil
}

// calendar is the COUNTER itself. Exchange wants exactly one ATTENDEE, who
// answers TENTATIVE, and reads the current time from the two X-MS-OLK fields.
// SEQUENCE repeats the organizer's number and is never raised by a guest. The
// owner's copy of an event can hold private notes, so apart from identifiers
// nothing goes in that the card does not show.
func (d proposal) calendar(now time.Time) string {
	e := d.event
	stamp := func(at time.Time) string { return at.UTC().Format("20060102T150405Z") }
	lines := []string{"BEGIN:VCALENDAR", "PRODID:-//Waddleby//Calendar//EN", "VERSION:2.0", "METHOD:COUNTER", "BEGIN:VEVENT", "UID:" + icsText(e.UID)}
	if !d.occurrence.IsZero() {
		lines = append(lines, "RECURRENCE-ID:"+stamp(d.occurrence))
	}
	lines = append(lines, "SEQUENCE:"+strconv.Itoa(e.Sequence), "DTSTAMP:"+stamp(now), "DTSTART:"+stamp(d.start), "DTEND:"+stamp(d.end),
		"ORGANIZER"+icsName(d.organizer())+":mailto:"+e.Organizer.Email,
		"ATTENDEE;PARTSTAT=TENTATIVE:mailto:"+e.self().Email,
		"SUMMARY:"+icsText(d.title))
	if d.note != "" {
		lines = append(lines, "COMMENT:"+icsText(d.note))
	}
	lines = append(lines, "X-MS-OLK-ORIGINALSTART:"+stamp(d.from), "X-MS-OLK-ORIGINALEND:"+stamp(d.to), "END:VEVENT", "END:VCALENDAR")
	var out strings.Builder
	for _, line := range lines {
		// A line has at most 75 bytes, and a character is never cut.
		width := 0
		for _, r := range line {
			if n := utf8.RuneLen(r); width+n > 75 {
				out.WriteString("\r\n ")
				width = 1 + n
			} else {
				width += n
			}
			out.WriteRune(r)
		}
		out.WriteString("\r\n")
	}
	return out.String()
}

func icsText(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.ToValidUTF8(s, ""))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	return strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\n", `\n`).Replace(s)
}

func icsName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if s == "" {
		return ""
	}
	return `;CN="` + s + `"`
}
