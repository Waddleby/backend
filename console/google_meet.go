package console

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

const meetBase = "https://meet.googleapis.com/v2/"

var meetCode = regexp.MustCompile("^[a-z]{3}-[a-z]{4}-[a-z]{3}$")
var recordName = regexp.MustCompile("^conferenceRecords/[a-zA-Z0-9_-]{1,256}$")

type meetResult struct {
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
}

func meetInstant(a googleArgs) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, a.str("at"))
	if err != nil || at.IsZero() || !meetCode.MatchString(a.str("meetingCode")) {
		return time.Time{}, errGoogleArguments
	}
	return at, nil
}

// One code can identify many calls. Anchor every retry to an instant during
// the original call. Never substitute the latest call or a similarly named Doc.
func (g googleReader) meet(ctx context.Context, a googleArgs, read bool) (meetResult, error) {
	at, err := meetInstant(a)
	if err != nil {
		return meetResult{}, err
	}
	var records struct {
		Items []struct {
			Name  string    `json:"name"`
			Start time.Time `json:"startTime"`
			End   time.Time `json:"endTime"`
		} `json:"conferenceRecords"`
		Next string `json:"nextPageToken"`
	}
	params := url.Values{"filter": {fmt.Sprintf(`space.meeting_code = "%s" AND start_time <= "%s"`, a.str("meetingCode"), at.UTC().Format(time.RFC3339Nano))}, "pageSize": {"2"}, "fields": {"conferenceRecords(name,startTime,endTime),nextPageToken"}}
	if err = g.read(ctx, meetBase+"conferenceRecords", params, &records); err != nil {
		return meetResult{}, err
	}
	var record string
	var start time.Time
	var finished bool
	for _, r := range records.Items {
		if r.Start.IsZero() || r.Start.After(at) || !r.End.IsZero() && !at.Before(r.End) {
			continue
		}
		if record != "" || !recordName.MatchString(r.Name) {
			return meetResult{}, errDenied
		}
		record, start, finished = r.Name, r.Start, !r.End.IsZero()
	}
	if record == "" {
		return meetResult{State: "unknown"}, nil
	}
	var sessions struct {
		Items []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"transcripts"`
		Next string `json:"nextPageToken"`
	}
	if err = g.read(ctx, meetBase+record+"/transcripts", url.Values{"fields": {"transcripts(name,state),nextPageToken"}, "pageSize": {"100"}}, &sessions); err != nil {
		return meetResult{}, err
	}
	if sessions.Next != "" || len(sessions.Items) > 16 {
		return meetResult{}, errGoogleLarge
	}
	if len(sessions.Items) == 0 {
		return meetResult{State: "off"}, nil
	}
	waiting := !finished
	for _, s := range sessions.Items {
		id, ok := strings.CutPrefix(s.Name, record+"/transcripts/")
		if !ok || !resourceID.MatchString(id) || id == "." || id == ".." {
			return meetResult{}, errDenied
		}
		switch s.State {
		case "STARTED":
			return meetResult{State: "active"}, nil
		case "ENDED":
			waiting = true
		case "FILE_GENERATED":
		default:
			return meetResult{State: "unknown"}, nil
		}
	}
	if waiting {
		return meetResult{State: "processing"}, nil
	}
	if !read {
		return meetResult{State: "ready"}, nil
	}
	type person struct {
		DisplayName string `json:"displayName"`
	}
	var people struct {
		Items []struct {
			Name  string `json:"name"`
			User  person `json:"signedinUser"`
			Guest person `json:"anonymousUser"`
		} `json:"participants"`
	}
	names := map[string]string{}
	if err = g.read(ctx, meetBase+record+"/participants", url.Values{"fields": {"participants(name,signedinUser(displayName),anonymousUser(displayName))"}, "pageSize": {"100"}}, &people); err != nil {
		return meetResult{}, err
	}
	for _, p := range people.Items {
		name := strings.Join(strings.Fields(p.User.DisplayName), " ")
		if name == "" {
			name = strings.Join(strings.Fields(p.Guest.DisplayName), " ")
		}
		if len(name) <= 160 && !strings.ContainsAny(name, "[]·") {
			names[p.Name] = name
		}
	}
	type entry struct {
		Speaker string    `json:"participant"`
		Text    string    `json:"text"`
		Start   time.Time `json:"startTime"`
	}
	var lines []entry
	budget := 60
	for _, s := range sessions.Items {
		args := url.Values{"pageSize": {"100"}, "fields": {"transcriptEntries(participant,text,startTime),nextPageToken"}}
		before := len(lines)
		for {
			if budget == 0 {
				return meetResult{}, errGoogleLarge
			}
			budget--
			var page struct {
				Items []entry `json:"transcriptEntries"`
				Next  string  `json:"nextPageToken"`
			}
			if err = g.read(ctx, meetBase+s.Name+"/entries", args, &page); err != nil {
				return meetResult{}, err
			}
			lines = append(lines, page.Items...)
			if page.Next == "" {
				break
			}
			if page.Next == args.Get("pageToken") {
				return meetResult{}, errDenied
			}
			args.Set("pageToken", page.Next)
		}
		if len(lines) == before {
			return meetResult{State: "unavailable"}, nil
		}
	}
	slices.SortStableFunc(lines, func(a, b entry) int { return a.Start.Compare(b.Start) })
	var text strings.Builder
	labels := map[string]string{}
	owners := map[string]string{}
	for _, row := range lines {
		if !strings.HasPrefix(row.Speaker, record+"/participants/") || row.Start.Before(start) || strings.TrimSpace(row.Text) == "" {
			return meetResult{}, errDenied
		}
		who := labels[row.Speaker]
		if who == "" {
			who = names[row.Speaker]
			if who == "" || owners[who] != "" {
				who = fmt.Sprintf("Speaker %d", len(labels)+1)
			}
			for owners[who] != "" {
				who += "*"
			}
			labels[row.Speaker] = who
			owners[who] = row.Speaker
		}
		t := int(row.Start.Sub(start).Seconds())
		fmt.Fprintf(&text, "[%02d:%02d] %s · %s\n", t/60, t%60, who, strings.Join(strings.Fields(row.Text), " "))
		if text.Len() > 1<<20 {
			return meetResult{}, errGoogleLarge
		}
	}
	return meetResult{State: "ready", Text: text.String()}, nil
}

// This paired-device operation can only invoke the two declared Meet reads.
// There is no arbitrary gateway call, provider URL, or cross-account fallback.
func (c *Console) meetRoute(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	revoked := c.Device(token)
	if !ok || len(r.Header.Values("Authorization")) != 1 || revoked == nil || r.Header.Get("X-Waddleby-Contract") != "v1" {
		w.WriteHeader(401)
		return
	}
	var in struct {
		Account string `json:"account"`
		Code    string `json:"meetingCode"`
		At      string `json:"at"`
		Read    *bool  `json:"read"`
	}
	if !decode(w, r, &in) {
		return
	}
	args := googleArgs{"meetingCode": in.Code, "at": in.At}
	if _, err := meetInstant(args); err != nil || in.Read == nil {
		w.WriteHeader(400)
		return
	}
	q := turn.ToolQuery{Account: in.Account, Tool: "check_meet_transcript"}
	if *in.Read {
		q.Tool = "read_meet_transcript"
	}
	c.mu.Lock()
	t, p, err := c.lookup(in.Account)
	rule, allowed := permitted(t, p, q, false)
	c.mu.Unlock()
	if err != nil || t.Service != "meet" || !allowed || rule.Mode != "allow" {
		w.WriteHeader(403)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	current := func() bool {
		select {
		case <-revoked:
			return false
		default:
			return ctx.Err() == nil && c.current(t, p.Rev)
		}
	}
	access, err := c.accountToken(ctx, t)
	if err != nil {
		w.WriteHeader(424)
		return
	}
	result, err := (googleReader{token: access, current: current}).meet(ctx, args, *in.Read)
	switch {
	case !current():
		w.WriteHeader(403)
	case errors.Is(err, mcpclient.ErrServiceDisabled):
		w.WriteHeader(503)
	case errors.Is(err, mcpclient.ErrAccessDenied):
		w.WriteHeader(424)
	case errors.Is(err, errGoogleLarge):
		w.WriteHeader(413)
	case err != nil:
		w.WriteHeader(502)
	default:
		_ = json.MarshalWrite(w, result)
	}
}
