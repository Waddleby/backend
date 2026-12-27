package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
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
func (f *fakeCalls) KeepCall(context.Context, string) error  { return nil }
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

func startManaged(t *testing.T, b *sideband) (*fakeCalls, *Server) {
	f := &fakeCalls{changed: make(chan struct{}), told: map[string]int{}, closed: make(chan struct{})}
	s := New(nil)
	m := &managedCall{ID: "046467dd-c16a-4c5d-9660-1b8066946222", Session: "live_1", store: f,
		voice: &liveVoice{key: "key", transport: http.DefaultTransport}, url: b.url}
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
	time.Sleep(50 * time.Millisecond) // The request arrives before the connection breaks.
	_ = c.CloseNow()
	c = b.next()
	// The provider replays the last seconds.
	b.say(c, heardAnswer, firstRequest)
	b.expect(c, "commentary", "Second result.")
	b.expect(c, "thinking", "accepted")
	f.mu.Lock()
	n := len(f.sent)
	f.mu.Unlock()
	if n != 1 {
		t.Fatal("request ran twice", n)
	}
	// Stopping the server leaves the call to the next process.
	s.Shutdown()
	select {
	case <-f.closed:
		t.Fatal("shutdown ended the call")
	default:
	}
}

func TestLiveTalk(t *testing.T) {
	at := func(kind, text string, start, end int) liveEvent {
		return liveEvent{Type: "session." + kind + "_transcript.delta", Delta: text, Start: &start, End: &end}
	}
	ask := func(id string, offset int) liveEvent {
		e := liveEvent{Type: "session.delegation.created", Offset: &offset}
		e.Delegation.ID, e.Delegation.Target = id, "client"
		return e
	}
	var talk liveTalk
	for _, e := range []liveEvent{
		at("input", "My dog is ill", 0, 800),
		at("input", "Find a", 40000, 40400), at("input", " vet", 40500, 40900), ask("one", 41000), ask("again", 41100),
		at("output", "Sure", 41200, 41500), at("input", "?", 41600, 41600), at("input", "And a taxi", 44000, 44800),
	} {
		talk.receive(e)
	}
	if id, words := talk.take(); id != "again" || words != "Find a vet?" {
		t.Fatalf("%q %q", id, words)
	}
	if id, _ := talk.take(); id != "" {
		t.Fatal("request without a delegation")
	}
	talk.receive(ask("late", 41050))
	talk.receive(ask("two", 45000))
	if id, words := talk.take(); id != "two" || words != "And a taxi" {
		t.Fatalf("%q %q", id, words)
	}
	talk.receive(ask("three", 47000))
	if id, words := talk.take(); id != "three" || words != "" {
		t.Fatalf("repeated words: %q %q", id, words)
	}
	lines, _ := json.Marshal(talk.heard())
	if string(lines) != `[{"from":"caller","text":"My dog is ill"},{"from":"caller","text":"Find a vet?"},{"from":"you","text":"Sure"},{"from":"caller","text":"And a taxi"}]` {
		t.Fatal(string(lines))
	}
}

func TestBrief(t *testing.T) {
	if got := brief("Take the train.\nhttps://example.org\nIt is faster.", 100); got != "Take the train.\nIt is faster." {
		t.Fatalf("%q", got)
	}
	if got := brief(strings.Repeat("列車は速いです。", 100), 100); len([]rune(got)) > 110 || !strings.HasSuffix(got, "。 […]") {
		t.Fatalf("%q", got)
	}
}
