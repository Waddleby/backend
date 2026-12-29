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
		if item, err := g.metadata(t.Context(), "new"); err != nil || item != (turn.GmailItem{ID: "new", Thread: "t", From: "no-reply@example.org", Subject: "Your login code", Automated: true}) || full != nil {
			t.Errorf("%q: %+v %v", mode, item, err)
		}
	}
}
