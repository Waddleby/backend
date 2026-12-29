package gateway

import (
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	airline = "Alpenflug <service@mail.alpenflug.example>"
	// The layout follows raw Gmail headers in Google's help community and the
	// examples of RFC 8601.
	envelope = "<bounces+847-ab=example.org@post.example>"
	genuine  = "mx.google.com;\r\n       dkim=pass header.i=@alpenflug.example header.s=s1-post header.b=wBhCLut7;\r\n       spf=pass (google.com: domain of bounce@post.example designates 192.0.2.1 as permitted sender) smtp.mailfrom=bounce@post.example;\r\n       dmarc=pass (p=REJECT sp=REJECT dis=NONE) header.from=mail.alpenflug.example"
)

// A stranger must not pass as someone else. A confirmed address can wake the
// owner at night.
func TestMailSender(t *testing.T) {
	const evil = "dkim=pass header.i=@evil.example; spf=pass smtp.mailfrom=a@evil.example; "
	for name, tc := range map[string]struct {
		from    string
		results []string
		want    bool
	}{
		"genuine":                 {airline, []string{genuine}, true},
		"quoted signature":        {airline, []string{`mx.google.com; dkim=fail header.i=@post.example; dkim=pass (good signature) header.i=@alpenflug.example header.b="Z9k/yZIA"; dmarc=pass header.from=mail.alpenflug.example`}, true},
		"no result":               {airline, nil, false},
		"none":                    {airline, []string{"mx.google.com; none"}, false},
		"forged":                  {airline, []string{"mx.google.com; " + evil + "dmarc=fail (p=NONE dis=NONE) header.from=mail.alpenflug.example"}, false},
		"passed on by a server":   {airline, []string{"mx.google.com; " + evil + "arc=pass (i=2 spf=pass dkim=pass dkdomain=alpenflug.example dmarc=pass fromdomain=alpenflug.example); dmarc=fail header.from=mail.alpenflug.example"}, false},
		"only the path is proven": {airline, []string{"mx.google.com; spf=pass smtp.mailfrom=a@alpenflug.example; dmarc=pass header.from=mail.alpenflug.example"}, false},
		"adds a second result":    {airline, []string{"mx.google.com; " + evil + "dmarc=fail header.from=mail.alpenflug.example", genuine}, false},
		"result of another host":  {airline, []string{"mail.evil.example" + strings.TrimPrefix(genuine, "mx.google.com")}, false},
		"result in quoted text":   {airline, []string{`mx.google.com; dkim=pass header.i=@evil.example; spf=pass smtp.mailfrom="a; dkim=pass header.i=@alpenflug.example; dmarc=pass header.from=alpenflug.example"@evil.example`}, false},
		"result in a comment":     {airline, []string{`mx.google.com; spf=pass (of a; dkim=pass header.i=@alpenflug.example; dmarc=pass header.from=alpenflug.example) smtp.mailfrom=evil.example`}, false},
		"proof for another name":  {"Alpenflug <service@alpenf1ug.example>", []string{genuine}, false},
		"hides its own domain":    {`"service@mail.alpenflug.example · x"@evil.example`, []string{"mx.google.com; " + evil + "dmarc=pass header.from=evil.example"}, false},
		"forwarded, still proven": {airline, []string{"mx.google.com; dkim=pass header.i=@alpenflug.example; arc=pass (i=2 dkim=pass dmarc=pass); spf=softfail smtp.mailfrom=a@post.example; dmarc=pass header.from=mail.alpenflug.example"}, true},
		"verdict too early":       {airline, []string{"mx.google.com; dkim=pass header.i=@alpenflug.example; dmarc=pass header.from=mail.alpenflug.example; spf=pass smtp.mailfrom=a@evil.example"}, false},
		"two senders":             {airline + ", a@evil.example", []string{genuine}, false},
	} {
		m := mailHead{headers: []mailHeader{{"From", tc.from}, {"Return-Path", envelope}}}
		for _, v := range tc.results {
			m.headers = append(m.headers, mailHeader{"Authentication-Results", v})
		}
		if got := m.sender(); (got == "service@mail.alpenflug.example") != tc.want || !tc.want && got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	// Gmail reports no DMARC result, but repeats the envelope sender.
	const crafted = `x); dkim=pass header.i=@alpenflug.example; dmarc=pass header.from=alpenflug.example; spf=pass (`
	for _, path := range []string{`"` + crafted + `"@evil.example`, crafted + "@evil.example"} {
		for _, header := range []string{"<" + path + ">", "<>", ""} {
			m := mailHead{headers: []mailHeader{{"From", airline}, {"Authentication-Results", "mx.google.com; spf=pass (google.com: domain of " + path + " designates 192.0.2.1 as permitted sender) smtp.mailfrom=" + path}, {"Return-Path", header}}}
			if m.sender() != "" {
				t.Error("believed the envelope", header)
			}
		}
	}
}

// The lookup reads headers of the one mail and of matches for its one address.
func TestKnownSender(t *testing.T) {
	const address, day = "service@mail.alpenflug.example", 24 * time.Hour
	at := time.Date(2030, 9, 17, 23, 50, 0, 0, time.UTC)
	type message struct {
		labels  []string
		age     time.Duration
		headers []mailHeader
	}
	inbox, sent := []string{"INBOX"}, []string{"SENT"}
	proven := []mailHeader{{"From", airline}, {"Return-Path", envelope}, {"Authentication-Results", genuine}}
	event := func(subject string, more ...mailHeader) message {
		return message{inbox, 0, slices.Concat(proven, []mailHeader{{"Subject", subject}}, more)}
	}
	cancelled := event("Your flight is cancelled")
	for name, tc := range map[string]struct {
		event       message
		sent, older []message
		want        bool
		searches    int
	}{
		"wrote to them":            {cancelled, []message{{sent, time.Hour, []mailHeader{{"Cc", "Max <max@example.org>, Service <" + strings.ToUpper(address) + ">"}}}}, nil, true, 1},
		"older mail":               {cancelled, nil, []message{{inbox, 8 * day, proven}}, true, 2},
		"stranger":                 {cancelled, nil, nil, false, 2},
		"wrote ahead this week":    {cancelled, nil, []message{{inbox, 6 * day, proven}}, false, 2},
		"older mail was forged":    {cancelled, nil, []message{{inbox, 30 * day, []mailHeader{{"From", airline}, {"Return-Path", envelope}}}}, false, 2},
		"address only in the name": {cancelled, nil, []message{{inbox, 30 * day, []mailHeader{{"From", `"` + address + `" <a@evil.example>`}, {"Return-Path", envelope}, {"Authentication-Results", genuine}}}}, false, 2},
		"older mail in spam":       {cancelled, nil, []message{{[]string{"SPAM"}, 30 * day, proven}}, false, 2},
		"only an absence note":     {cancelled, []message{{sent, time.Hour, []mailHeader{{"To", address}, {"Auto-Submitted", "auto-replied"}}}}, nil, false, 2},
		"wrote to someone similar": {cancelled, []message{{sent, day, []mailHeader{{"To", "service@mail.alpenflug.example.org"}}}}, nil, false, 2},
		"not confirmed":            {message{inbox, 0, []mailHeader{{"From", airline}, {"Subject", "Cancelled"}}}, nil, []message{{inbox, 30 * day, proven}}, false, 0},
		"forwards a stranger":      {event("WG: Your flight is cancelled"), nil, []message{{inbox, 30 * day, proven}}, false, 0},
		"passes on a stranger":     {event("Cancelled", mailHeader{"Reply-To", "a@evil.example"}), nil, []message{{inbox, 30 * day, proven}}, false, 0},
		"automatic reply":          {event("Automatic reply: Your flight is cancelled", mailHeader{"In-Reply-To", "<1@evil.example>"}), nil, []message{{inbox, 30 * day, proven}}, false, 0},
		"mailing list":             {event("Cancelled", mailHeader{"List-Id", "<talk.alpenflug.example>"}), nil, []message{{inbox, 30 * day, proven}}, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			mails := map[string]message{"event": tc.event}
			searches := 0
			previous := http.DefaultTransport
			defer func() { http.DefaultTransport = previous }()
			http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
				q := r.URL.Query()
				reply := func(v any) (*http.Response, error) {
					raw, err := json.Marshal(v)
					return gmailResponse(200, string(raw)), err
				}
				if r.URL.Path == "/gmail/v1/users/me/messages" {
					searches++
					found, prefix := tc.sent, "sent"
					switch q.Get("q") {
					case "{to:" + address + " cc:" + address + " bcc:" + address + "} before:1915919400":
						if q.Get("labelIds") != "SENT" {
							t.Error("searched more than sent mail")
						}
					case "from:" + address + " before:1915314600":
						found, prefix = tc.older, "older"
					default:
						t.Error("unexpected search", q)
					}
					if q.Get("fields") != "messages(id)" || q.Has("includeSpamTrash") {
						t.Error("excess search", q)
					}
					ids := []map[string]string{}
					for i, m := range found {
						id := prefix + string(rune('a'+i))
						mails[id] = m
						ids = append(ids, map[string]string{"id": id})
					}
					return reply(map[string]any{"messages": ids})
				}
				id := strings.TrimPrefix(r.URL.Path, "/gmail/v1/users/me/messages/")
				m, ok := mails[id]
				names := map[byte]string{'e': "From,Subject,Authentication-Results,Return-Path,List-Id,Reply-To,In-Reply-To,References", 's': "To,Cc,Bcc,Auto-Submitted,Precedence,X-Autoreply", 'o': "From,Authentication-Results,Return-Path"}[id[0]]
				if !ok || q.Get("format") != "metadata" || strings.Join(q["metadataHeaders"], ",") != names || q.Get("fields") != "id,labelIds,internalDate,payload(headers(name,value))" {
					t.Error("excess message access", id, q)
					return nil, io.EOF
				}
				var headers []map[string]string
				for _, h := range m.headers {
					headers = append(headers, map[string]string{"name": h.Name, "value": h.Value})
				}
				return reply(map[string]any{"id": id, "labelIds": m.labels, "internalDate": strconv.FormatInt(at.Add(-m.age).UnixMilli(), 10), "payload": map[string]any{"headers": headers}})
			})
			got, err := googleReader{token: "access", current: func() bool { return true }}.checkSender(t.Context(), "event")
			if want := map[bool]string{true: `{"known":true}`, false: `{"known":false}`}[tc.want]; err != nil || got != want || searches != tc.searches {
				t.Error(got, "after", searches, "searches for", slices.Collect(maps.Keys(mails)), err)
			}
		})
	}
}
