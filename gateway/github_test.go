package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/turn"
)

// Like GitHub, this server offers notifications only on request. Without the
// tool, automatic checks and webhooks cannot be enabled.
func TestGitHubNotifications(t *testing.T) {
	provider := func(r *http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "github", Version: "1"}, nil)
		sets := strings.Split(r.Header.Get("X-MCP-Toolsets"), ",")
		add := func(name string) {
			s.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{StructuredContent: []any{map[string]any{"id": "7"}}}, nil
				})
		}
		if r.Header.Get("X-MCP-Toolsets") == "" || slices.Contains(sets, "default") {
			add("list_issues")
		}
		if slices.Contains(sets, "notifications") {
			add(turn.PollTool("github"))
		}
		return s
	}
	server := httptest.NewServer(mcp.NewStreamableHTTPHandler(provider, &mcp.StreamableHTTPOptions{Stateless: true}))
	defer server.Close()
	names := func(service string) (*mcpclient.Remote, []string) {
		remote, err := new(Service).connect(t.Context(), target{Service: service, URL: server.URL, Token: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(remote.Close)
		var out []string
		for _, tool := range remote.Tools {
			out = append(out, tool.Name)
		}
		return remote, out
	}
	remote, tools := names("github")
	if !slices.Equal(tools, []string{"list_issues", "list_notifications"}) {
		t.Fatal("missing GitHub tools", tools)
	}
	out, err := remote.Invoke(t.Context(), "list_notifications", remote.Tools[1].Fingerprint, `{}`, func() bool { return true })
	if err != nil || out != `[{"id":"7"}]` {
		t.Fatal(out, err)
	}
	if _, tools := names("linear"); !slices.Equal(tools, []string{"list_issues"}) {
		t.Fatal("sent GitHub settings to another provider", tools)
	}
}
