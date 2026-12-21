package console

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
)

func TestMeetDeviceTranscript(t *testing.T) {
	c, mux := testServer(t)
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	e := settings.Entry{ID: "google_0123456789abcdef", Name: "Work", GrantID: "example", Token: `{"client_id":"client","refresh_token":"fixture","scopes":["https://www.googleapis.com/auth/meetings.space.readonly"]}`}
	if err := settings.Save(c.accountDir("meet"), "config", settings.File{Entries: []settings.Entry{e}}); err != nil {
		t.Fatal(err)
	}
	c.oauth.items = map[string]*oauth2.Token{e.ID: {AccessToken: "test", RefreshToken: "fixture"}}
	token := strings.Repeat("b", 64)
	c.access.revoked[digest(token)] = make(chan struct{})
	state := "STARTED"
	record := `{"name":"conferenceRecords/right","startTime":"2026-12-01T11:00:00Z"}`
	count, reads := 0, 0
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		count++
		if r.URL.Host != "meet.googleapis.com" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test" {
			t.Fatal("unexpected route")
		}
		var body string
		switch r.URL.Path {
		case "/v2/conferenceRecords":
			if !strings.Contains(r.URL.Query().Get("filter"), "abc-defg-hij") {
				t.Fatal("no meeting filter")
			}
			body = `{"conferenceRecords":[` + record + `,{"name":"conferenceRecords/wrong","startTime":"2026-11-24T11:00:00Z","endTime":"2026-11-24T12:00:00Z"}]}`
		case "/v2/conferenceRecords/right/transcripts":
			body = `{"transcripts":[{"name":"conferenceRecords/right/transcripts/one","state":"` + state + `"}]}`
			if state == "" {
				body = "{}"
			}
		case "/v2/conferenceRecords/right/participants":
			reads++
			body = `{"participants":[{"name":"conferenceRecords/right/participants/one","signedinUser":{"displayName":"Sam"}}]}`
		case "/v2/conferenceRecords/right/transcripts/one/entries":
			reads++
			body = `{"transcriptEntries":[{"participant":"conferenceRecords/right/participants/one","startTime":"2026-12-01T11:01:01Z","text":"second"}],"nextPageToken":"next"}`
			if r.URL.Query().Get("pageToken") == "next" {
				body = `{"transcriptEntries":[{"participant":"conferenceRecords/right/participants/one","startTime":"2026-12-01T11:00:01Z","text":"first"}]}`
			}
		default:
			t.Fatalf("unexpected resource %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	call := func(key, id string, read bool, status int, want string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"account": id, "meetingCode": "abc-defg-hij", "at": "2026-12-01T11:12:00Z", "read": read})
		req := httptest.NewRequest("POST", "https://example.org/v1/settings/meet", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Waddleby-Contract", "v1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out meetResult
		if w.Code != status || status == 200 && (json.Unmarshal(w.Body.Bytes(), &out) != nil || out.State != want) {
			t.Fatalf("status %d state %s, expected %d %s", w.Code, out.State, status, want)
		}
		if !read && out.Text != "" {
			t.Fatal("status leaked text")
		}
		return out.Text
	}
	id := e.ID + ".meet"
	call("wrong", id, false, 401, "")
	call(token, id, true, 403, "")
	call(token, e.ID+".drive", false, 403, "")
	if count != 0 {
		t.Fatal("unapproved call")
	}
	call(token, id, false, 200, "active")
	state = ""
	call(token, id, false, 200, "off")
	state = "ENDED"
	call(token, id, false, 200, "processing")
	record = `{"name":"conferenceRecords/right","startTime":"2026-12-01T11:00:00Z","endTime":"2026-12-01T12:00:00Z"}`
	state = "FILE_GENERATED"
	call(token, id, false, 200, "ready")
	if reads != 0 {
		t.Fatal("prefetched speech")
	}
	_, p, err := c.lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range p.Tools {
		p.Tools[i].Mode = "allow"
	}
	if err = settings.Save(c.policyDir(), "permissions-"+id, p); err != nil {
		t.Fatal(err)
	}
	if got := call(token, id, true, 200, "ready"); got != "[00:01] Sam · first\n[01:01] Sam · second\n" || reads != 3 {
		t.Fatal("bad timeline", got)
	}
	record = `{"name":"conferenceRecords/old","startTime":"2026-11-01T11:00:00Z","endTime":"2026-11-01T12:00:00Z"}`
	call(token, id, true, 200, "unknown")
	if reads != 3 {
		t.Fatal("read stale meeting")
	}
}
