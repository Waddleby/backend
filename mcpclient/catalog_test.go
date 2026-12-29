package mcpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDiscoveryAndRead(t *testing.T) {
	if Validate([]Server{{Name: "books", URL: "http://example.org", Tools: []string{"find"}}}) == nil {
		t.Fatal("accepted non-HTTPS endpoint")
	}
	// The SDK orders tools by name. The only permitted read is on page three.
	svc := mcp.NewServer(&mcp.Implementation{Name: "catalog", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
	for _, name := range []string{"find", "delete", "extra"} {
		svc.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: name != "delete"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: req.Params.Name + " result"}}}, nil
		})
	}
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return svc }, nil))
	defer endpoint.Close()
	remote, err := Connect(t.Context(), endpoint.URL, "", []string{"find"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if len(remote.Tools) != 1 || remote.Tools[0].Name != "find" || !remote.Tools[0].Read {
		t.Fatalf("unexpected tools: %v", remote.Tools)
	}
	fp := remote.Tools[0].Fingerprint
	for _, tc := range []struct {
		name, fingerprint string
		allowed           bool
	}{
		{"delete", fp, true},
		{"extra", fp, true},
		{"find", "stale", true},
		{"find", fp, false},
	} {
		if _, err := remote.Invoke(t.Context(), tc.name, tc.fingerprint, "{}", func() bool { return tc.allowed }); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("expected refusal for %s: %v", tc.name, err)
		}
	}
	if text, err := remote.Invoke(t.Context(), "find", fp, "{}", func() bool { return true }); err != nil || text != "find result" {
		t.Fatal(text, err)
	}
}
