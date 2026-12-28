package mcpclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestBoundResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+1))
	}))
	defer server.Close()
	client := http.Client{Transport: auth("")}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	n, err := io.Copy(io.Discard, resp.Body)
	if _, ok := errors.AsType[*http.MaxBytesError](err); !ok || n != 1<<20 {
		t.Fatalf("read %d bytes: %v", n, err)
	}
}

// Extra headers reach every request. An empty fingerprint skips only the
// comparison, never the tool's presence or the final permission check.
func TestHeadersAndRewordedTool(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "find", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Group") != "inbox" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing header", r.Method, r.Header)
		}
		handler.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	remote, err := Connect(t.Context(), endpoint.URL, "fixture", nil, http.Header{"X-Group": {"inbox"}})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	yes, no := func() bool { return true }, func() bool { return false }
	if out, err := remote.Invoke(t.Context(), "find", "", "{}", yes); err != nil || out != "found" {
		t.Fatal(out, err)
	}
	for _, v := range []struct {
		name, fingerprint string
		permit            func() bool
	}{{"find", "outdated", yes}, {"other", "", yes}, {"find", "", no}} {
		if _, err := remote.Invoke(t.Context(), v.name, v.fingerprint, "{}", v.permit); err == nil {
			t.Fatal("unexpected call", v.name, v.fingerprint)
		}
	}
}
