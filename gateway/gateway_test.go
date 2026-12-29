package gateway

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/settings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

func connectServers(t *testing.T, c *Service, url string, tools []string, names ...string) {
	t.Helper()
	var f settings.File
	for _, name := range names {
		f.Entries = append(f.Entries, settings.Entry{ID: name, Name: name, URL: url, Token: "secret-credential", Tools: tools})
	}
	if err := settings.Save(c.accountDir("mcp"), "config", f); err != nil {
		t.Fatal(err)
	}
}

func TestGatewayExactConsent(t *testing.T) {
	c, mux := testServer(t)
	c.Metrics = telemetry.New("gateway", io.Discard)
	var calls atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	add := func(name, description string, read bool) {
		server.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: read}}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if req.Params.Name == "post" && string(req.Params.Arguments) != `{"text":"original"}` {
				t.Error("wrong arguments")
			}
			calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fixture result"}}}, nil
		})
	}
	add("read", "read a record", true)
	add("post", "write a record", false)
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	defer endpoint.Close()
	connectServers(t, c, endpoint.URL, []string{"read", "post"}, "work", "personal")
	edit := func(e gatewayEdit, want int) {
		data, _ := json.Marshal(e)
		req := httptest.NewRequest("POST", "https://console.example/v1/settings/gateway", strings.NewReader(string(data)))
		req.Header.Set("Authorization", "Bearer fixture-session")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s got %d", e.Action, w.Code)
		}
	}
	ctx := t.Context()
	scope := turn.Scope{Topic: "topic"}
	q := turn.ToolQuery{Action: "call_mcp_tool", Account: "work", Tool: "read", Arguments: "{}"}
	block := func(s turn.Scope, q turn.ToolQuery) {
		t.Helper()
		if _, err := c.Invoke(ctx, s, q); err == nil {
			t.Fatal("unexpected access", q)
		}
	}
	for _, id := range []string{"work", "personal"} {
		edit(gatewayEdit{Action: "discover", ID: id}, 200)
	}
	block(scope, q)
	_, p, err := c.lookup(q.Account)
	if err != nil || len(p.Tools) != 2 {
		t.Fatal("discovery", err, p.Tools)
	}
	perm := gatewayEdit{Action: "save", ID: q.Account, Rev: p.Rev, Modes: map[string]string{"read": "allow", "post": "allow"}}
	edit(perm, 422)
	perm.Modes["post"] = "ask"
	edit(perm, 200)
	edit(perm, 409)
	other := q
	other.Account = "personal"
	block(scope, other)
	auto := turn.Scope{Scheduled: true, Topic: "topic"}
	block(auto, q)
	if routes, err := c.firstReview(); err != nil || len(routes) != 0 {
		t.Fatal("manual account included in automatic review")
	}
	if out, err := c.Invoke(ctx, scope, q); err != nil || out != "fixture result" {
		t.Fatal(out, err)
	}
	post := q
	post.Tool = "post"
	post.Arguments = `{"text":"original"}`
	block(auto, post)
	request := func() string {
		data, err := c.Invoke(ctx, scope, post)
		var ticket struct {
			ID string `json:"reviewId"`
		}
		if err != nil || json.Unmarshal([]byte(data), &ticket) != nil || ticket.ID == "" {
			t.Fatal(err, data)
		}
		return ticket.ID
	}
	id := request()
	if calls.Load() != 1 {
		t.Fatal("executed before approval")
	}
	if _, err := verdict(t, c, "approve", id); err != nil {
		t.Fatal(err)
	}
	if _, err := verdict(t, c, "approve", id); err == nil {
		t.Fatal("decided twice")
	}
	result := turn.ToolQuery{Action: "mcp_result", Tool: id}
	block(auto, result)
	block(turn.Scope{Topic: "different"}, result)
	if data, err := c.Invoke(ctx, scope, result); err != nil || !strings.Contains(data, "fixture result") {
		t.Fatal(data, err)
	}
	id = request()
	if _, err := verdict(t, c, "decline", id); err != nil {
		t.Fatal(err)
	}
	if _, err := verdict(t, c, "approve", id); err == nil {
		t.Fatal("decided twice")
	}
	id = request()
	_, p, _ = c.lookup(q.Account)
	perm.Rev = p.Rev
	perm.Automation = true
	perm.Modes["post"] = "blocked"
	edit(perm, 200)
	if _, err := verdict(t, c, "approve", id); err == nil {
		t.Fatal("decided twice")
	}
	block(scope, post)
	if routes, err := c.firstReview(); err != nil || len(routes) != 1 || routes["work"] == "" {
		t.Fatal("wrong eligible accounts for review")
	}
	if _, err := c.Invoke(ctx, auto, q); err != nil {
		t.Fatal(err)
	}
	add("read", "changed semantics", true)
	block(scope, q)
	if calls.Load() != 3 {
		t.Fatal("unexpected dispatch count", calls.Load())
	}
	for _, auth := range []bool{false, true} {
		req := httptest.NewRequest("GET", "https://console.example/v1/settings/gateway", nil)
		if auth {
			req.Header.Set("Authorization", "Bearer fixture-session")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		data, _ := io.ReadAll(w.Result().Body)
		if !auth && w.Code != 401 || auth && (w.Code != 200 || !strings.Contains(string(data), "work") || strings.Contains(string(data), endpoint.URL)) {
			t.Fatal("inventory access", w.Code)
		}
	}
}

func TestPollPolicy(t *testing.T) {
	c, mux := testServer(t)
	c.Providers["linear"] = true
	if err := os.Mkdir(filepath.Join(c.Root, "linear"), 0700); err != nil {
		t.Fatal(err)
	}
	send(t, mux, "fixture-session", &change{Service: "linear", Entry: settings.Values{"name": "Work", "token": "synthetic"}}, 204)
	targets, err := c.targets()
	if err != nil || len(targets) != 1 {
		t.Fatal("missing account")
	}
	home := targets[0]
	tool := turn.PollTool(home.Service)
	p := policy{Binding: home.binding(), Rev: "one", Tools: []rule{{Name: tool, Read: true, Mode: "allow"}}}
	if err = settings.Save(c.policyDir(), "permissions-"+home.ID, p); err != nil {
		t.Fatal(err)
	}
	fast := true
	edit := gatewayEdit{ID: home.ID, Rev: "one", Action: "save", Fast: &fast, Modes: map[string]string{tool: "allow"}}
	if c.changePolicy(t.Context(), edit) == nil {
		t.Fatal("expedited mode granted background permission")
	}
	edit.Poll = true
	edit.Automation = true
	if err = c.changePolicy(t.Context(), edit); err != nil {
		t.Fatal(err)
	}
	raw, err := c.list(turn.Scope{Scheduled: true})
	var accounts []turn.ToolAccount
	if err != nil || json.Unmarshal([]byte(raw), &accounts) != nil || len(accounts) != 1 || !accounts[0].FastUntil.After(time.Now().Add(59*time.Minute)) {
		t.Fatal("missing deadline")
	}
	q := turn.ToolQuery{Action: "inspect_mcp_tool", Account: home.ID, Tool: tool}
	if _, err = c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: "one"}, q); err == nil {
		t.Fatal("stale policy")
	}
	if _, err = c.Invoke(t.Context(), turn.Scope{Scheduled: true, PollRevision: accounts[0].Revision}, q); err != nil {
		t.Fatal("active check denied", err)
	}
	// A worker cannot downgrade to interactive permissions or use another route.
	for _, scope := range []turn.Scope{{Topic: "topic", Routes: map[string]string{home.ID: accounts[0].Revision}}, {Scheduled: true, Topic: "topic", Routes: map[string]string{home.ID: "stale"}}} {
		if _, err = c.Invoke(t.Context(), scope, turn.ToolQuery{Account: home.ID, Action: "call_mcp_tool", Tool: tool, Arguments: "{}"}); err == nil {
			t.Fatal("unbound worker read")
		}
	}
	edit.Rev = accounts[0].Revision
	edit.Fast = nil
	edit.Poll = false
	if err = c.changePolicy(t.Context(), edit); err != nil {
		t.Fatal(err)
	}
	_, p, err = c.lookup(home.ID)
	if err != nil || !p.FastUntil.IsZero() || p.Poll {
		t.Fatal("disable did not clear fast check")
	}
}

func TestPairedAppsProjection(t *testing.T) {
	c, _ := testServer(t)
	connectServers(t, c, "https://hidden.invalid/mcp", []string{"list", "update"}, "example")
	routes, err := c.targets()
	if err != nil || len(routes) != 1 {
		t.Fatal("missing account")
	}
	account := routes[0]
	p := policy{Binding: account.binding(), Rev: "private-revision", Tools: []rule{
		{Name: "list", Read: true, Description: "hidden tool description", Mode: "allow"},
		{Name: "update", Mode: "ask"},
	}}
	if err := settings.Save(c.policyDir(), "permissions-"+account.ID, p); err != nil {
		t.Fatal(err)
	}
	apps, err := c.LinkedApps()
	if err != nil || len(apps.Items) != 1 || apps.Items[0].Reads != 1 || apps.Items[0].Review != 1 || apps.Items[0].Poll {
		t.Fatal("wrong linked status")
	}
	data, err := json.Marshal(apps)
	if err != nil || strings.Contains(string(data), "secret-credential") || strings.Contains(string(data), "hidden") || strings.Contains(string(data), "private-revision") {
		t.Fatal("sensitive metadata on paired route")
	}
}

func TestGatewayDiagnostics(t *testing.T) {
	var logs bytes.Buffer
	c := &Service{Root: t.TempDir(), Metrics: telemetry.New("gateway", &logs)}
	const marker = "SENTINEL_PRIVATE"
	_, err := c.Gateway(t.Context(), turn.Scope{Topic: marker}, turn.ToolQuery{Action: marker, Account: marker, Tool: marker, Arguments: marker})
	if !errors.Is(err, turn.GatewayFailure("policy")) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%s: %w", marker, mcpclient.ErrServiceDisabled), "disabled"},
		{mcpclient.ErrAccessDenied, "denied"},
		{turn.GatewayDelay{}, "rate"},
		{context.Canceled, "canceled"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New(marker), "unavailable"},
	} {
		if got := gatewayOutcome(t.Context(), tc.err); got != tc.want {
			t.Errorf("got %s want %s", got, tc.want)
		}
	}
	w := httptest.NewRecorder()
	c.Metrics.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if strings.Contains(logs.String()+w.Body.String(), marker) || !strings.Contains(w.Body.String(), `waddleby_gateway_requests_total{operation="other",outcome="policy"} 1`) {
		t.Fatal("unexpected diagnostics")
	}
}

func TestReadOnlyScope(t *testing.T) {
	c, _ := testServer(t)
	connectServers(t, c, "https://hidden.invalid/mcp", []string{"list", "update"}, "example")
	routes, err := c.targets()
	if err != nil || len(routes) != 1 {
		t.Fatal("missing account")
	}
	p := policy{Binding: routes[0].binding(), Rev: "r1", Tools: []rule{{Name: "update", Mode: "ask"}}}
	if err := settings.Save(c.policyDir(), "permissions-"+routes[0].ID, p); err != nil {
		t.Fatal(err)
	}
	change := turn.ToolQuery{Action: "call_mcp_tool", Account: routes[0].ID, Tool: "update", Arguments: "{}"}
	scope := turn.Scope{Topic: "topic", Origin: "origin", ReadOnly: true}
	if _, err := c.Invoke(t.Context(), scope, change); !errors.Is(err, errDenied) || len(c.reviews) != 0 {
		t.Fatal("a side question asked for approval", err, len(c.reviews))
	}
	if out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "list_mcp_tools"}); err != nil || strings.Contains(out, "update") {
		t.Fatal("a side question was offered a change", out, err)
	}
	if _, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "mcp_result"}); !errors.Is(err, errDenied) {
		t.Fatal("a side question read approval results", err)
	}
	likely := turn.ToolQuery{Action: turn.OfferTools, Arguments: `{"likely":["example.update","example.list"],"used":["other.update"]}`}
	if out, err := c.Invoke(t.Context(), scope, likely); err != nil || strings.Contains(out, "update") {
		t.Fatal("a side question got a change up front", out, err)
	}
	scope.ReadOnly = false
	// The account has no rule for list, so only update is permitted.
	if out, err := c.Invoke(t.Context(), scope, likely); err != nil || !strings.Contains(out, `"tool":"update"`) || strings.Contains(out, `"tool":"list"`) {
		t.Fatal("likely tools ignore permissions", out, err)
	}
	if out, err := c.Invoke(t.Context(), scope, turn.ToolQuery{Action: "list_mcp_tools"}); err != nil || !strings.Contains(out, "update") {
		t.Fatal("the conversation lost its own access", out, err)
	}
	// A change that was sent ahead of its turn must not even ask.
	change.Ahead = true
	if _, err := c.Invoke(t.Context(), scope, change); !errors.Is(err, turn.OutOfTurn) || len(c.reviews) != 0 {
		t.Fatal("a change ran beside the reads of its step", err, len(c.reviews))
	}
}
