package gateway

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestLoginCode(t *testing.T) {
	for _, tc := range []struct{ subject, body, want string }{
		{"482913 is your Example verification code", "", "482913"},
		{"Your login code", "Hi Mia,\n\nuse 482913 to continue.", "482913"},
		{"Your login code", "Requested on 26 December 2026 from 8001 Zurich.\n\n482 913\n\nCall 0800 123 456 for help.", "482913"},
		{"Welcome back", "Here is your verification code:\n\n482913\n\n© 2026 Example, 548 Market Street 94107", "482913"},
		{"Example confirmation code: HJK-9LM", "Your sign-in code is HJK-9LM.", "HJK-9LM"},
		{"Sign in", "Your one-time password: k7Qp2x", "k7Qp2x"},
		{"Your code", "G-482913 is your verification code. Don't share it.", "G-482913"},
		// Unsure is better than wrong.
		{"Your login code", "Open the app in December 2026.", ""},
		{"Re: Your login code", "482913 does not work for me", ""},
		{"[acme/web] Fix the login code 482913", "", ""},
		{"Your pickup code is 7731", "", ""},
		{"Lunch", "See you at 12:30, room 4021", ""},
	} {
		if got := loginCode(tc.subject, tc.body); got != tc.want {
			t.Errorf("%q %q: %q, want %q", tc.subject, tc.body, got, tc.want)
		}
	}
}

func TestNewCodeReachesOnlyItsField(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	now := time.Now()
	fresh, stale := now.Add(-time.Minute).UnixMilli(), now.Add(-time.Hour).UnixMilli()
	page := `<html><head><title>1234567</title><style>.a{width:600000px}</style></head><body><p>Your login code</p><b>48</b><b>29</b><b>13</b><p>Expires soon</p></body></html>`
	var full []string
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if r.URL.Query().Get("format") == "full" {
			full = append(full, id)
			if id == "broken" {
				return nil, errors.New("offline")
			}
			return gmailResponse(200, fmt.Sprintf(`{"id":%q,"payload":{"mimeType":"text/html","body":{"data":%q}}}`, id, base64.RawURLEncoding.EncodeToString([]byte(page)))), nil
		}
		subject, snippet, at, list := "Your login code", "Use the code below", fresh, ""
		switch id {
		case "old":
			at = stale
		case "list":
			list = `,{"name":"List-Id","value":"example"}`
		case "plain":
			subject, snippet = "Lunch on Friday", "Shall we go?"
		case "broken":
			snippet = "Your code is 482913 &amp; expires soon"
		}
		return gmailResponse(200, fmt.Sprintf(`{"id":%q,"threadId":"t","labelIds":["INBOX"],"internalDate":"%d","snippet":%q,"payload":{"headers":[{"name":"From","value":"no-reply@example.org"},{"name":"Subject","value":%q}%s]}}`, id, at, snippet, subject, list)), nil
	})
	g := googleReader{token: "fixture", codes: codesNotify, current: func() bool { return true }}
	for id, want := range map[string]string{"new": "482913", "broken": "482913", "old": "", "list": "", "plain": ""} {
		item, err := g.metadata(t.Context(), id)
		if err != nil || item.Code != want || strings.Contains(item.Subject, "482913") {
			t.Errorf("%s: %+v %v", id, item, err)
		}
	}
	if len(full) != 2 {
		t.Error("read the text of other mail", full)
	}
	for _, mode := range []string{"", "hide", codesShow} {
		g.codes, full = mode, nil
		if item, err := g.metadata(t.Context(), "new"); err != nil || item != (turn.GmailItem{ID: "new", Thread: "t", From: "no-reply@example.org", Subject: "Your login code"}) || full != nil {
			t.Errorf("%q: %+v %v", mode, item, err)
		}
	}
}
