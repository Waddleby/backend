package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"waddleby.local/waddleby/chat"
)

type fakeCalls struct {
	mu      sync.Mutex
	changed chan struct{}
	sent    []chat.Command
	news    []chat.CallNews
	told    map[string]int
	closed  chan struct{}
	kept    time.Time
	ends    bool
}

func (f *fakeCalls) Watch() <-chan struct{} { f.mu.Lock(); defer f.mu.Unlock(); return f.changed }
func (f *fakeCalls) add(n chat.CallNews) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.news = append(f.news, n)
	close(f.changed)
	f.changed = make(chan struct{})
}
func (f *fakeCalls) Send(_ context.Context, c chat.Command, _ string) (chat.Page, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.ContainsFunc(f.sent, func(o chat.Command) bool { return o.CommandID == c.CommandID }) {
		return chat.Page{}, chat.ErrConflict
	}
	f.sent = append(f.sent, c)
	return chat.Page{}, nil
}
func (f *fakeCalls) CallNews(context.Context, string) ([]chat.CallNews, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.news), func(n chat.CallNews) bool { return f.told[n.Turn] > 0 }), nil
}
func (f *fakeCalls) Tell(_ context.Context, turn string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told[turn]++
	return f.told[turn] == 1, nil
}
func (f *fakeCalls) Untell(_ context.Context, turn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.told, turn)
	return nil
}
func (f *fakeCalls) KeepCall(_ context.Context, _ string, ends bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept, f.ends = time.Now(), ends
	return nil
}
func (f *fakeCalls) CloseCall(context.Context, string) error { close(f.closed); return nil }

type sideEvent struct {
	Type       string  `json:"type"`
	ID         string  `json:"event_id"`
	Delegation *string `json:"delegation_id"`
	Content    string  `json:"content"`
}

// sideband plays the provider. Every accepted connection arrives on joined.
type sideband struct {
	t      *testing.T
	url    string
	joined chan *websocket.Conn
}

func newSideband(t *testing.T) *sideband {
	b := &sideband{t: t, joined: make(chan *websocket.Conn, 4)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live_1/attach" || r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		b.joined <- conn
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	b.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return b
}

func (b *sideband) next() *websocket.Conn {
	b.t.Helper()
	select {
	case c := <-b.joined:
		return c
	case <-time.After(5 * time.Second):
		b.t.Fatal("the server did not join the call")
		return nil
	}
}

func (b *sideband) say(c *websocket.Conn, events ...string) {
	b.t.Helper()
	for _, e := range events {
		if err := c.Write(b.t.Context(), websocket.MessageText, []byte(e)); err != nil {
			b.t.Fatal(err)
		}
	}
}

func (b *sideband) expect(c *websocket.Conn, kind, text string) sideEvent {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 5*time.Second)
	defer cancel()
	var e sideEvent
	if err := wsjson.Read(ctx, c, &e); err != nil {
		b.t.Fatal("nothing arrived", kind, text, err)
	}
	if e.Type != "session."+kind+".append" || !strings.Contains(e.Content, text) || e.ID == "" {
		b.t.Fatalf("want %s %q, got %+v", kind, text, e)
	}
	return e
}

func startManaged(t *testing.T, b *sideband, hold ...func(*managedCall)) (*fakeCalls, *Server) {
	f := &fakeCalls{changed: make(chan struct{}), told: map[string]int{}, closed: make(chan struct{})}
	s := New(nil)
	m := &managedCall{ID: "046467dd-c16a-4c5d-9660-1b8066946222", Session: "live_1", store: f,
		voice: &liveVoice{URL: OpenAIVoice, Key: "key", Model: LiveModel, transport: http.DefaultTransport}, url: b.url}
	for _, set := range hold {
		set(m)
	}
	// As in joinCall, the deadline of the handshake ends before the call does.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	conn, err := m.attach(ctx)
	cancel()
	if err != nil || !s.follow(m, conn) {
		t.Fatal("no connection", err)
	}
	t.Cleanup(func() {
		select {
		case <-s.closing:
		default:
			s.Shutdown()
		}
	})
	return f, s
}

const (
	heardQuestion = `{"type":"session.output_transcript.delta","event_id":"a","start_ms":0,"end_ms":900,"delta":"Zurich or Bern?"}`
	heardAnswer   = `{"type":"session.input_transcript.delta","event_id":"b","start_ms":1200,"end_ms":1900,"delta":"The second one"}`
	firstRequest  = `{"type":"session.delegation.created","event_id":"c","offset_ms":2000,"delegation":{"id":"d1","target":"client"}}`
	smallTalk     = `{"type":"session.input_transcript.delta","event_id":"e","start_ms":9000,"end_ms":9900,"delta":"Okay, thanks. How are you?"}`
)

func TestManagedCall(t *testing.T) {
	b := newSideband(t)
	f, _ := startManaged(t, b)
	c := b.next()
	b.say(c, `{"type":"session.input_audio.append","audio":"`+strings.Repeat("A", 64<<10)+`"}`,
		`{"type":"session.output_audio.delta","event_id":"b","start_ms":0,"end_ms":20,"delta":"AAAA"}`,
		heardQuestion, heardAnswer, firstRequest, firstRequest)
	if e := b.expect(c, "thinking", "accepted"); e.Delegation == nil || *e.Delegation != "d1" {
		t.Fatal("wrong delegation", e)
	}
	f.mu.Lock()
	request := f.sent[0]
	f.mu.Unlock()
	for i, l := range request.Heard {
		if since := time.Since(l.At); since < transcriptLag || since > time.Minute {
			t.Fatal("a spoken line has no usable time", l)
		}
		request.Heard[i].At = time.Time{}
	}
	if len(f.sent) != 1 || request.Body != "The second one" || !request.VoiceRequest || request.CallID == "" || !chat.ValidID(request.CommandID) ||
		!slices.Equal(request.Heard, []chat.CallLine{{From: chat.Assistant, Text: "Zurich or Bern?"}, {From: chat.Caller, Text: "The second one"}}) {
		t.Fatalf("%+v", request)
	}
	// The caller moved on. The result still arrives, and later research too.
	b.say(c, smallTalk)
	f.add(chat.CallNews{Turn: request.CommandID, Body: "I am looking into Bern."})
	if e := b.expect(c, "commentary", "looking into Bern"); e.Delegation == nil || *e.Delegation != "d1" {
		t.Fatal("result lost its request", e)
	}
	f.add(chat.CallNews{Turn: "research", Research: "Hotels in Bern", Body: "Take the Lake Hotel.\nhttps://example.org/lake\n"})
	e := b.expect(c, "commentary", "Take the Lake Hotel.")
	if e.Delegation != nil || !strings.Contains(e.Content, `"Hotels in Bern"`) || strings.Contains(e.Content, "https://") {
		t.Fatal("research", e)
	}
	// A refused result comes back once, shorter.
	long := chat.CallNews{Turn: "long", Body: strings.Repeat("A long sentence about hotels. ", 200)}
	f.add(long)
	first := b.expect(c, "commentary", "A long sentence")
	b.say(c, `{"type":"error","error":{"code":"content_too_long","client_event_id":"`+first.ID+`"}}`)
	second := b.expect(c, "commentary", "A long sentence")
	if len(second.Content) >= len(first.Content) || len(first.Content) > 1700 {
		t.Fatal("not shortened", len(first.Content), len(second.Content))
	}
	b.say(c, `{"type":"session.closed"}`)
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("call stayed open")
	}
}

// A lost connection repeats what the provider never confirmed and nothing else.
func TestManagedCallReconnects(t *testing.T) {
	b := newSideband(t)
	f, s := startManaged(t, b)
	c := b.next()
	f.add(chat.CallNews{Turn: "one", Body: "First result."})
	e := b.expect(c, "commentary", "First result.")
	b.say(c, `{"type":"session.commentary.appended","client_event_id":"`+e.ID+`"}`)
	f.add(chat.CallNews{Turn: "two", Body: "Second result."})
	b.expect(c, "commentary", "Second result.")
	b.say(c, heardAnswer, firstRequest)
	b.expect(c, "thinking", "accepted")
	_ = c.CloseNow()
	c = b.next()
	// The provider replays the last seconds.
	b.say(c, heardAnswer, firstRequest)
	b.expect(c, "commentary", "Second result.")
	// Only what is new runs.
	b.say(c, `{"type":"session.input_transcript.delta","event_id":"n1","start_ms":5000,"end_ms":5900,"delta":"And in Basel?"}`,
		`{"type":"session.delegation.created","event_id":"n2","offset_ms":6000,"delegation":{"id":"d2","target":"client"}}`)
	b.expect(c, "thinking", "accepted")
	f.mu.Lock()
	sent := slices.Clone(f.sent)
	f.mu.Unlock()
	if len(sent) != 2 || sent[0].Body != "The second one" || sent[1].Body != "And in Basel?" {
		t.Fatal("a request ran twice", sent)
	}
	// Stopping the server leaves the call to the next process.
	s.Shutdown()
	select {
	case <-f.closed:
		t.Fatal("shutdown ended the call")
	default:
	}
}

// Only the caller's own words keep a browser session open. Signing out and the
// hour end the call at the provider, whatever the page does.
func TestCallHoldsSession(t *testing.T) {
	b := newSideband(t)
	web := &fakeSessions{key: "tab", ended: make(chan struct{})}
	s := New(nil)
	s.Web = web
	signedIn := context.WithValue(t.Context(), sessionKey{}, "tab")
	hold := func(until time.Duration) func(*managedCall) {
		return func(m *managedCall) {
			m.holder, m.until = s.holder(signedIn, voiceOffer{ChatID: m.ID}), time.Now().Add(until)
		}
	}
	hungUp := func(f *fakeCalls, c *websocket.Conn) {
		t.Helper()
		var e sideEvent
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := wsjson.Read(ctx, c, &e); err != nil || e.Type != "session.close" {
			t.Fatal("the call went on", e, err)
		}
		b.say(c, `{"type":"session.closed"}`)
		select {
		case <-f.closed:
		case <-ctx.Done():
			t.Fatal("call stayed open")
		}
	}
	f, _ := startManaged(t, b, hold(time.Hour))
	c := b.next()
	// A muted microphone still sends audio, and the voice may talk to itself.
	b.say(c, `{"type":"session.input_audio.append","audio":"AAAA"}`, heardQuestion)
	for i, sound := range []string{".", "[noise]", " —", "♪", "(soft ", "music)", "…"} {
		b.say(c, fmt.Sprintf(`{"type":"session.input_transcript.delta","start_ms":%d,"end_ms":%d,"delta":%q}`, 100*i, 100*i+90, sound))
	}
	f.add(chat.CallNews{Turn: "one", Body: "Still quiet."})
	b.expect(c, "commentary", "Still quiet.")
	if n := web.heard.Load(); n != 0 {
		t.Fatal("silence kept the session open", n)
	}
	// The provider replays words after a reconnect.
	b.say(c, heardAnswer, heardAnswer, strings.Replace(heardAnswer, `"event_id":"b",`, "", 1), firstRequest)
	b.expect(c, "thinking", "accepted")
	if n := web.heard.Load(); n != 1 {
		t.Fatal("speech was not counted once", n)
	}
	close(web.ended)
	hungUp(f, c)

	web.ended = make(chan struct{})
	f, _ = startManaged(t, b, hold(0))
	hungUp(f, b.next())

	// After a restart nobody knows the device, and the browser session is gone.
	web.withdrawn = make(chan struct{})
	resumed := func(c chat.LiveCall) func(*managedCall) {
		return func(m *managedCall) {
			old := s.resume(&liveVoice{}, c)
			m.holder, m.until = old.holder, old.until
		}
	}
	f, _ = startManaged(t, b, resumed(chat.LiveCall{Started: time.Now(), Ends: true}))
	hungUp(f, b.next())
	f, _ = startManaged(t, b, resumed(chat.LiveCall{Started: time.Now().Add(-longestCall)}))
	hungUp(f, b.next())
	f, _ = startManaged(t, b, resumed(chat.LiveCall{Started: time.Now()}))
	c = b.next()
	b.say(c, heardAnswer, firstRequest)
	b.expect(c, "thinking", "accepted")
	close(web.withdrawn)
	hungUp(f, c)
}

type unreachable struct{ until time.Time }

func (u unreachable) RoundTrip(*http.Request) (*http.Response, error) {
	if time.Now().Before(u.until) {
		return nil, errors.New("no network")
	}
	return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
}

// A call can go on at the provider while only the server cannot reach it. Then
// signing out keeps trying to hang up, and a browser session keeps its call up
// to the hour. Any other call is given up after a minute.
func TestCallOutlivesOutage(t *testing.T) {
	gone := make(chan struct{})
	close(gone)
	for name, c := range map[string]struct {
		holder                 holder
		outage, atLeast, below time.Duration
		ends                   bool
	}{
		"device":             {holder{}, 5 * time.Minute, 0, 2 * time.Minute, false},
		"signed out":         {holder{gone: gone}, 5 * time.Minute, 5 * time.Minute, 6 * time.Minute, true},
		"browser":            {holder{heard: func() {}}, 40 * time.Minute, 40 * time.Minute, 41 * time.Minute, false},
		"browser, no return": {holder{heard: func() {}}, 24 * time.Hour, longestCall + hangUpFor - time.Minute, longestCall + hangUpFor + time.Minute, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, start := &fakeCalls{closed: make(chan struct{})}, time.Now()
				m := &managedCall{Session: "live_1", holder: c.holder, store: f, url: "http://provider.test", voice: &liveVoice{transport: unreachable{start.Add(c.outage)}}}
				if m.heard != nil {
					m.until = start.Add(longestCall)
				}
				m.run(t.Context(), nil)
				if waited := time.Since(start); waited < c.atLeast || waited > c.below {
					t.Fatal("gave up after", waited)
				}
				// A restart meanwhile finds the call, and ends it only if it must.
				if time.Since(f.kept) > 30*time.Second || f.ends != c.ends {
					t.Fatal("a restart would forget or continue the call", f.kept, f.ends)
				}
				<-f.closed
			})
		})
	}
}
