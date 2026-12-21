package gateway

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type eventFixture struct {
	fixture
	delivered int
	fail      bool
}

func (*eventFixture) MeetSpaces(context.Context, turn.ToolAccount) ([]string, error) {
	return []string{"abc-defg-hij"}, nil
}
func (f *eventFixture) MeetReady(_ context.Context, a turn.ToolAccount, code string, start, end time.Time) error {
	if a.Principal != "calendar-identity" || code != "abc-defg-hij" || end.Sub(start) != time.Minute {
		return errDenied
	}
	if f.fail {
		return errors.New("temporarily busy")
	}
	f.delivered++
	return nil
}
func TestMeetEventDelivery(t *testing.T) {
	ctx := t.Context()
	c, _ := testServer(t)
	f := &eventFixture{}
	c.Store = f
	c.Google = &oauth2.Config{ClientID: "client"}
	if err := c.PrepareGoogle(); err != nil {
		t.Fatal(err)
	}
	const topic = "projects/example/topics/transcripts"
	const sub = "projects/example/subscriptions/waddleby"
	if err := c.ConfigureMeetEvents(topic, sub, `{"type":"service_account","client_email":"fixture@example.org","private_key":"unused"}`); err != nil {
		t.Fatal(err)
	}
	calID := "google_1111111111111111.calendar"
	meetID := "google_2222222222222222.meet"
	c.oauth.items = map[string]*oauth2.Token{}
	setup := func(service, id, tool string, events bool) {
		key, _, _ := strings.Cut(id, ".")
		entry := settings.Entry{ID: key, Name: "Studio", GrantID: service + "-identity", Token: `{"client_id":"client","refresh_token":"offline","scopes":["https://www.googleapis.com/auth/meetings.space.readonly","https://www.googleapis.com/auth/calendar.events.readonly"]}`}
		c.oauth.items[key] = &oauth2.Token{RefreshToken: "offline", AccessToken: "account"}
		if err := settings.Save(c.accountDir(service), "config", settings.File{Entries: []settings.Entry{entry}}); err != nil {
			t.Fatal(err)
		}
		target, policy, err := c.lookup(id)
		if err != nil {
			t.Fatal(err)
		}
		policy.Binding = target.binding()
		policy.Rev = service
		policy.Automation = true
		for i := range policy.Tools {
			if policy.Tools[i].Name == tool {
				policy.Tools[i].Mode = "allow"
			}
		}
		if service == "calendar" {
			policy.Poll = true
			policy.Notes = meetID
			policy.NotesRev = "meet"
			policy.MeetEvents = events
		}
		if err := settings.Save(c.policyDir(), "permissions-"+id, policy); err != nil {
			t.Fatal(err)
		}
	}
	setup("calendar", calID, "list_events", false)
	setup("meet", meetID, "read_meet_transcript", false)
	if grants, _ := c.eventGrants(); len(grants) != 0 {
		t.Fatal("subscribed without opt-in")
	}
	setup("calendar", calID, "list_events", true)
	grants, err := c.eventGrants()
	if err != nil || len(grants) != 1 {
		t.Fatal(err, len(grants))
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	creates, renews, reads, acks := 0, 0, 0, 0
	var item meetMessage
	item.Ack = "delivery"
	item.Message.Attr = map[string]string{"ce-type": transcriptGenerated, "ce-source": "//workspaceevents.googleapis.com/subscriptions/one", "ce-subject": "//meet.googleapis.com/spaces/room"}
	item.Message.Data = []byte(`{"transcript":{"name":"conferenceRecords/test/transcripts/doc"}}`)
	makeSub := func(expires time.Time) workspaceSub {
		row := workspaceSub{Name: "subscriptions/one", Target: meetTarget + "spaces/room", Events: []string{transcriptGenerated}, State: "ACTIVE", Expires: expires}
		row.Endpoint.Topic = topic
		return row
	}
	var active []workspaceSub
	http.DefaultTransport = googleTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "pubsub.googleapis.com" {
			if r.Header.Get("Authorization") != "Bearer subscriber" {
				t.Fatal("wrong subscriber key")
			}
		} else if r.Header.Get("Authorization") != "Bearer account" {
			t.Fatal("wrong account")
		}
		out := "{}"
		switch r.Method + " " + r.URL.Host + r.URL.Path {
		case "GET workspaceevents.googleapis.com/v1/subscriptions":
			out, _ = encode(map[string]any{"subscriptions": active})
		case "GET meet.googleapis.com/v2/spaces/abc-defg-hij":
			out = `{"name":"spaces/room","meetingCode":"abc-defg-hij"}`
		case "POST workspaceevents.googleapis.com/v1/subscriptions", "PATCH workspaceevents.googleapis.com/v1/subscriptions/one":
			data, _ := io.ReadAll(r.Body)
			if r.Method == "POST" {
				if !strings.Contains(string(data), transcriptGenerated) || !strings.Contains(string(data), topic) {
					t.Fatal("wrong scope")
				}
				creates++
			} else {
				if r.URL.Query().Get("updateMask") != "ttl" {
					t.Fatal("missing renewal mask")
				}
				renews++
			}
			active = []workspaceSub{makeSub(time.Now().Add(24 * time.Hour))}
			out, _ = encode(map[string]any{"done": true, "response": active[0]})
		case "POST pubsub.googleapis.com/v1/" + sub + ":pull":
			out, _ = encode(map[string]any{"receivedMessages": []meetMessage{item}})
		case "POST pubsub.googleapis.com/v1/" + sub + ":acknowledge":
			var b struct {
				IDs []string `json:"ackIds"`
			}
			if json.UnmarshalRead(r.Body, &b) != nil || len(b.IDs) != 1 || b.IDs[0] != "delivery" {
				t.Fatal("wrong ack")
			}
			acks++
		case "GET meet.googleapis.com/v2/conferenceRecords/test":
			reads++
			out = `{"name":"conferenceRecords/test","space":"spaces/room","startTime":"2026-12-01T00:00:00Z","endTime":"2026-12-01T00:01:00Z"}`
		case "GET meet.googleapis.com/v2/conferenceRecords/test/transcripts/doc":
			out = `{"name":"conferenceRecords/test/transcripts/doc","state":"FILE_GENERATED"}`
		default:
			t.Fatalf("unexpected operation %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out))}, nil
	})
	watches, ok := c.syncWatches(ctx, grants)
	if !ok || len(watches) != 1 || creates != 1 {
		t.Fatal("missing watch", ok, creates)
	}
	if _, ok = c.syncWatches(ctx, grants); !ok || creates != 1 || renews != 0 {
		t.Fatal("duplicated after restart")
	}
	active[0].Expires = time.Now().Add(10 * time.Minute)
	if _, ok = c.syncWatches(ctx, grants); !ok || renews != 1 {
		t.Fatal("renewal failed")
	}
	client := oauth2.NewClient(ctx, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "subscriber"}))
	f.fail = true
	if err = c.pullMeet(ctx, client, watches); err == nil || acks != 0 {
		t.Fatal("acked before commit", err)
	}
	f.fail = false
	if err = c.pullMeet(ctx, client, watches); err != nil || acks != 1 || f.delivered != 1 {
		t.Fatal("redelivery", err)
	}
	item.Message.Attr["ce-subject"] = meetTarget + "spaces/other"
	if err = c.pullMeet(ctx, client, watches); err != nil || reads != 2 || acks != 2 {
		t.Fatal("accepted cross-space notification", err)
	}
	item.Message.Attr["ce-subject"] = meetTarget + "spaces/room"
	setup("calendar", calID, "list_events", false)
	if err = c.pullMeet(ctx, client, watches); err != nil || reads != 2 || f.delivered != 1 {
		t.Fatal("delivered after disabling", err)
	}
}
