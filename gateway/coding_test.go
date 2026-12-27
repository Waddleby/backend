package gateway

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// computer answers like T3 Code 0.1.19 does to an outside agent. Its replies
// were taken from a real server.
type computer struct {
	*httptest.Server
	mu       sync.Mutex
	scope    string
	epoch    string
	expired  bool
	down     bool
	threads  map[string]map[string]any
	said     map[string]string
	asks     map[string]string // request to thread
	approval map[string]int
	events   map[string][]map[string]any
	calls    []string
	revoked  []string
}

func newComputer(t *testing.T) *computer {
	c := &computer{scope: "orchestration:read", epoch: "one", threads: map[string]map[string]any{}, said: map[string]string{}, asks: map[string]string{}, approval: map[string]int{}, events: map[string][]map[string]any{}}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(w, v)
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]string{"issuer": c.URL, "authorization_endpoint": c.URL + "/oauth/mcp/authorize", "token_endpoint": c.URL + "/oauth/mcp/token", "registration_endpoint": c.URL + "/oauth/mcp/register"})
	})
	mux.HandleFunc("POST /oauth/mcp/register", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_ = json.MarshalWrite(w, map[string]string{"client_id": "client.signed"})
	})
	mux.HandleFunc("POST /oauth/mcp/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("code") != "good" || r.FormValue("code_verifier") == "" || r.FormValue("resource") != c.URL+"/mcp" {
			w.WriteHeader(400)
			return
		}
		write(w, map[string]any{"access_token": "token", "token_type": "Bearer", "expires_in": 2592000, "scope": c.scope})
	})
	mux.HandleFunc("POST /oauth/mcp/revoke", func(_ http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.revoked = append(c.revoked, r.FormValue("token"))
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.down {
			w.WriteHeader(502)
			return
		}
		if c.expired || r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(401)
			return
		}
		var in struct {
			Method string `json:"method"`
			Params struct {
				Name   string         `json:"name"`
				Cursor *string        `json:"cursor"`
				Args   map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.UnmarshalRead(r.Body, &in) != nil || r.Header.Get("Mcp-Name") != in.Params.Name || r.Header.Get("Mcp-Method") != in.Method {
			w.WriteHeader(400)
			return
		}
		c.calls = append(c.calls, in.Params.Name)
		if in.Method == "events/poll" {
			all := c.events[in.Params.Name]
			from, gap := len(all), false
			if in.Params.Cursor != nil {
				epoch, at, _ := strings.Cut(*in.Params.Cursor, ".")
				from = 0
				if gap = epoch != c.epoch; !gap {
					_, _ = fmt.Sscan(at, &from)
				}
			}
			events := []map[string]any{}
			for _, e := range all[from:] {
				events = append(events, map[string]any{"data": e})
			}
			write(w, map[string]any{"result": map[string]any{"events": events, "cursor": fmt.Sprintf("%s.%d", c.epoch, len(all)), "truncated": gap, "hasMore": false, "nextPollMs": 30000}})
			return
		}
		content, ok := c.tool(in.Params.Name, in.Params.Args)
		if !ok {
			write(w, map[string]any{"result": map[string]any{"isError": true, "content": []any{}}})
			return
		}
		write(w, map[string]any{"result": map[string]any{"isError": false, "structuredContent": content}})
	})
	c.Server = httptest.NewServer(mux)
	t.Cleanup(c.Close)
	return c
}

func (c *computer) tool(name string, args map[string]any) (any, bool) {
	id, _ := args["threadId"].(string)
	switch name {
	case "t3_environment_read":
		return map[string]string{"environmentId": "studio", "label": "Studio Mac"}, true
	case "t3_project_list":
		return map[string]any{"projects": []map[string]any{{"id": "p1", "title": "north-app", "archivedAt": nil, "deletedAt": nil}, {"id": "p2", "title": "diary", "archivedAt": nil, "deletedAt": nil}}, "nextCursor": nil}, true
	case "t3_thread_list":
		rows := []map[string]any{}
		for _, row := range c.threads {
			if row["projectId"] == args["projectId"] {
				rows = append(rows, row)
			}
		}
		return map[string]any{"threads": rows, "nextCursor": nil}, true
	case "t3_thread_read":
		row := c.threads[id]
		if row == nil {
			return nil, false
		}
		head := map[string]any{}
		for k, v := range row {
			if k != "waitingForInput" {
				head[k] = v
			}
		}
		questions := []string{}
		for request, thread := range c.asks {
			if thread == id {
				questions = append(questions, request)
			}
		}
		head["pendingQuestionRequestIds"], head["pendingRequestCount"] = questions, len(questions)+c.approval[id]
		return map[string]any{"thread": head, "recentRuns": []map[string]any{{"runId": row["latestRunId"], "status": row["status"], "requestedAt": "2026-12-27T10:00:00Z", "startedAt": "2026-12-27T10:00:01Z", "completedAt": nil}},
			"items": []map[string]any{{"position": 1, "type": "user_message", "text": "secret request"}, {"position": 2, "type": "assistant_message", "text": c.said[id], "updatedAt": "2026-12-27T10:01:00Z"}}, "earlierPosition": nil}, true
	case "t3_pending_request":
		request, _ := args["requestId"].(string)
		if c.asks[request] != id {
			return nil, false
		}
		return map[string]any{"requestId": request, "questions": []map[string]any{{"id": "q", "header": "Build", "question": "Which build?", "options": []map[string]string{{"label": "Atlas", "description": "Ready"}, {"label": "Birch", "description": ""}}}}}, true
	}
	return nil, false
}

func (c *computer) set(id, project, status string, waiting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.threads[id] = map[string]any{"threadId": id, "projectId": project, "title": "Thread " + id, "status": status, "latestRunId": "run-" + id, "model": "claude-opus-5-6", "waitingForInput": waiting,
		"blockedOnThreadWait": false, "pendingBackgroundTasks": []any{}, "parentThreadId": nil, "relationshipToParent": nil, "updatedAt": time.Now().UTC().Format(time.RFC3339Nano),
		"pullRequests": []map[string]any{{"number": 214, "url": "https://github.com/north/app/pull/214", "state": "open"}}}
}

func (c *computer) emit(kind, thread, project string, fields map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := map[string]any{"id": kind + thread, "type": kind, "occurredAt": time.Now().UTC().Format(time.RFC3339Nano), "projectId": project, "threadId": thread, "parentThreadId": nil, "isSubagentChild": false}
	maps.Copy(e, fields)
	c.events[kind] = append(c.events[kind], e)
}

type codingStore struct {
	fixture
	mu        sync.Mutex
	reports   []connector.CodingReport
	withdrawn []string
	fail      bool
}

func (s *codingStore) Coding(_ context.Context, r connector.CodingReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("worker restarting")
	}
	if !r.Valid() {
		return errors.New("invalid report")
	}
	s.reports = append(s.reports, r)
	return nil
}
func (s *codingStore) WithdrawReports(_ context.Context, id string) error {
	s.withdrawn = append(s.withdrawn, id)
	return nil
}
func (s *codingStore) take(t *testing.T) connector.CodingReport {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reports) != 1 {
		t.Fatalf("%d reports", len(s.reports))
	}
	r := s.reports[0]
	s.reports = nil
	return r
}

func codingService(t *testing.T) (*Service, *codingStore) {
	store := &codingStore{}
	c := &Service{Root: t.TempDir(), Store: store, Providers: map[string]bool{"t3code": true}}
	for _, dir := range []string{c.accountDir(t3code.ID), c.policyDir()} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := settings.Save(c.accountDir(t3code.ID), "config", settings.File{Rev: "A"}); err != nil {
		t.Fatal(err)
	}
	return c, store
}

func post(h http.Handler, path string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest("POST", "http://127.0.0.1:8080"+path, strings.NewReader(string(raw)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// signIn walks the browser flow and returns where it ends.
func signIn(t *testing.T, c *Service, address, code, id string) string {
	t.Helper()
	file, err := settings.Read[settings.File](c.accountDir(t3code.ID), "config")
	if err != nil {
		t.Fatal(err)
	}
	entry := map[string]any{"name": "Studio Mac", "url": address}
	if id != "" {
		entry["id"] = id
	}
	h := c.handler()
	w := post(h, "/v1/settings", map[string]any{"service": "t3code", "rev": file.Rev, "formRev": settings.Definition("t3code").Revision(), "remove": false, "reauthorize": id != "", "entry": entry})
	var start struct {
		URL string `json:"url"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &start) != nil {
		t.Fatal("start", w.Code, w.Body)
	}
	u, err := url.Parse(start.URL)
	if err != nil || u.Query().Get("resource") != strings.TrimSuffix(address, "/mcp")+"/mcp" || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal(start.URL)
	}
	r := httptest.NewRequest("GET", "http://127.0.0.1:8080/oauth/t3code/callback?"+url.Values{"state": {u.Query().Get("state")}, "code": {code}}.Encode(), nil)
	for _, cookie := range w.Result().Cookies() {
		r.AddCookie(cookie)
	}
	back := httptest.NewRecorder()
	h.ServeHTTP(back, r)
	return back.Header().Get("Location")
}

func TestCodingFollowsOnlySharedProjects(t *testing.T) {
	mac := newComputer(t)
	c, store := codingService(t)
	mac.scope = "orchestration:read orchestration:operate"
	if at := signIn(t, c, mac.URL+"/mcp", "good", ""); at != "/?linked=access" || len(mac.revoked) != 1 {
		t.Fatal("a sign-in that can act must be refused and ended", at, mac.revoked)
	}
	mac.scope = "orchestration:read"
	if at := signIn(t, c, mac.URL+"/mcp", "bad", ""); at != "/?linked=failed" {
		t.Fatal(at)
	}
	if at := signIn(t, c, mac.URL+"/mcp", "good", ""); at != "/?linked=linked" {
		t.Fatal(at)
	}
	file, _ := settings.Read[settings.File](c.accountDir(t3code.ID), "config")
	id := file.Entries[0].ID
	if !agenttools.CodingAccount(id) {
		t.Fatal(id)
	}
	if at := signIn(t, c, mac.URL, "good", ""); at != "/?linked=failed" {
		t.Fatal("linked one computer twice", at)
	}

	now := time.Now()
	check := func() { t.Helper(); now = now.Add(31 * time.Second); c.checkCoding(t.Context(), now) }
	mac.set("mcp:1", "p1", "running", false)
	mac.set("mcp:9", "p2", "running", true)
	mac.asks["ask-9"] = "mcp:9"
	mac.said["mcp:1"] = "Added an index."
	check()
	if r := store.take(t); len(r.Threads)+len(r.Shared) != 0 {
		t.Fatal("shared before the owner chose", r)
	}

	h := c.handler()
	save := func(rev string, projects ...string) (int, codingPage) {
		var page codingPage
		w := post(h, "/v1/settings/coding", codingRequest{Action: "save", ID: id, Rev: rev, Projects: projects})
		_ = json.Unmarshal(w.Body.Bytes(), &page)
		return w.Code, page
	}
	if code, _ := save("", "p1", "nope"); code != 422 {
		t.Fatal(code)
	}
	code, page := save("", "p1")
	if code != 200 || len(page.Projects) != 1 || len(page.Choices) != 2 {
		t.Fatal(code, page)
	}
	if code, _ := save("", "p2"); code != 409 {
		t.Fatal("stale revision", code)
	}
	check()
	r := store.take(t)
	if len(r.Threads) != 1 || r.Threads[0].State != "working" || r.Threads[0].Said != "Added an index." || r.Threads[0].PullRequest.Number != 214 || r.Threads[0].Since == nil || r.Account.User != "t3code:studio" {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(fmt.Sprint(r), "diary") || strings.Contains(fmt.Sprint(r), "secret") {
		t.Fatal("told about another project or the owner's prompt", r)
	}
	check()
	if len(store.reports) != 0 {
		t.Fatal("reported without a change")
	}

	// A question opens and closes.
	mac.set("mcp:1", "p1", "running", true)
	mac.asks["ask-1"] = "mcp:1"
	mac.emit(t3code.Needs, "mcp:1", "p1", map[string]any{"requestId": "ask-1", "kind": "user_input"})
	check()
	r = store.take(t)
	if len(r.Open) != 1 || r.Open[0].Questions[0].Prompt != "Which build?" || r.Threads[0].State != "question" {
		t.Fatalf("%+v", r)
	}
	asked := r.Open[0].ID
	delete(mac.asks, "ask-1")
	mac.set("mcp:1", "p1", "completed", false)
	mac.said["mcp:1"] = "All tests pass. Should I drop the old index?"
	mac.emit(t3code.Resolved, "mcp:1", "p1", map[string]any{"requestId": "ask-1", "kind": "user_input", "resolution": "resolved"})
	mac.emit(t3code.Settled, "mcp:1", "p1", map[string]any{"runId": "run-mcp:1", "outcome": "completed"})
	mac.emit(t3code.Settled, "mcp:9", "p2", map[string]any{"runId": "run-mcp:9", "outcome": "completed"})
	// The worker is away. The same events must come again.
	store.fail = true
	check()
	store.fail = false
	c.codingLinks = nil // as after a restart of the gateway
	check()
	r = store.take(t)
	if len(r.Open) != 0 || r.Closed[asked] != "resolved" || len(r.Ended) != 1 || !strings.Contains(r.Ended[0].Text, "drop the old index?") || r.Ended[0].Resource != "thread:mcp:1" {
		t.Fatalf("%+v", r)
	}

	// T3 Code restarted and forgot its events. A run that ended before is not
	// news again, but the threads are read once more.
	mac.epoch, mac.events = "two", map[string][]map[string]any{}
	mac.set("mcp:2", "p1", "running", true)
	mac.approval["mcp:2"] = 1
	check()
	r = store.take(t)
	if len(r.Ended) != 0 || len(r.Open) != 1 || len(r.Open[0].Questions) != 0 {
		t.Fatalf("after a restart: %+v", r)
	}
	first := r.Open[0].ID
	c.codingLinks = nil
	check()
	if r = store.take(t); r.Open[0].ID != first {
		t.Fatal("the same approval got another name")
	}

	// Tools see the same projects and nothing else.
	list, err := c.Invoke(t.Context(), turn.Scope{Topic: "t"}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.CodingList, Arguments: `{}`})
	if err != nil || strings.Contains(list, "mcp:9") || !strings.Contains(list, `"approval"`) {
		t.Fatal(list, err)
	}
	for thread, want := range map[string]bool{"mcp:1": true, "mcp:9": false, "mcp:404": false} {
		out, err := c.Invoke(t.Context(), turn.Scope{Topic: "t"}, turn.ToolQuery{Action: "call_mcp_tool", Account: id, Tool: agenttools.CodingRead, Arguments: `{"id":"` + thread + `"}`})
		if err != nil || strings.Contains(out, `"messages"`) != want {
			t.Fatal(thread, out, err)
		}
	}
	for _, call := range mac.calls {
		switch call {
		case "t3_environment_read", "t3_project_list", "t3_thread_list", "t3_thread_read", "t3_pending_request", t3code.Settled, t3code.Needs, t3code.Resolved:
		default:
			t.Fatal("called", call)
		}
	}

	// A sleeping laptop is mentioned once, and only after a while.
	mac.down = true
	for range 16 {
		now = now.Add(5 * time.Minute)
		c.checkCoding(t.Context(), now)
	}
	if r = store.take(t); !r.Unreachable {
		t.Fatalf("%+v", r)
	}
	mac.down, mac.expired = false, true
	now = now.Add(5 * time.Minute)
	c.checkCoding(t.Context(), now)
	check()
	if r = store.take(t); !r.SignedOut {
		t.Fatalf("%+v", r)
	}

	// Signing in again keeps the projects and ends the old session.
	mac.expired = false
	if at := signIn(t, c, mac.URL, "good", id); at != "/?linked=linked" || len(store.withdrawn) != 0 {
		t.Fatal(at, store.withdrawn)
	}
	check()
	if r = store.take(t); len(r.Shared) != 1 || len(r.Threads) != 2 {
		t.Fatalf("%+v", r)
	}
	revoked := len(mac.revoked)
	c.endCodingSessions(t.Context())
	if len(mac.revoked) != revoked+1 {
		t.Fatal("old session kept")
	}
	file, _ = settings.Read[settings.File](c.accountDir(t3code.ID), "config")
	if w := post(h, "/v1/settings", map[string]any{"service": "t3code", "rev": file.Rev, "formRev": settings.Definition("t3code").Revision(), "remove": true, "entry": map[string]any{"id": id}}); w.Code != 204 || len(store.withdrawn) != 1 {
		t.Fatal(w.Code, store.withdrawn)
	}
	if saved, err := settings.Read[map[string]jsontext.Value](c.policyDir(), "coding-"+id); err != nil || len(saved) != 0 {
		t.Fatal("kept the selection", saved, err)
	}
	check()
	if len(store.reports) != 0 {
		t.Fatal("reported after disconnecting")
	}
}
