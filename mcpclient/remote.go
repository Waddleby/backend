package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var ErrUnavailable = errors.New("MCP server or tool unavailable")
var validTool = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	Fingerprint string          `json:"fingerprint"`
	Read        bool            `json:"read"`
}
type Remote struct {
	session   *mcp.ClientSession
	transport *trackedTransport
	Tools     []Tool
}

func (r *Remote) Close() { _ = r.session.Close() }

// One origin per session. No redirects, server-initiated reads or unbounded catalogs.
// A remote hint alone never grants unattended execution. The optional header
// carries provider settings, never credentials.
func Connect(ctx context.Context, endpoint, token string, allowed []string, header http.Header) (*Remote, error) {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	transport := &trackedTransport{auth: auth(token), header: header}
	hc := &http.Client{Timeout: 14 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	client := mcp.NewClient(&mcp.Implementation{Name: "Waddleby", Version: "v1"}, &mcp.ClientOptions{MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true}})
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return nil, transport.unavailable(err)
	}
	r := &Remote{session: s, transport: transport}
	seen := map[string]bool{}
	total := 0
	for t, err := range s.Tools(ctx, nil) {
		if err != nil || t == nil || seen[t.Name] || len(seen) >= 512 {
			r.Close()
			return nil, transport.unavailable(err)
		}
		seen[t.Name] = true
		if !validTool.MatchString(t.Name) || len(allowed) > 0 && !slices.Contains(allowed, t.Name) {
			continue
		}
		schema, e := json.Marshal(t.InputSchema)
		if e != nil || len(schema) > 32<<10 || len(schema) == 0 || schema[0] != '{' {
			continue
		}
		raw, e := json.Marshal(t)
		total += len(raw)
		if e != nil || total > 4<<20 {
			r.Close()
			return nil, ErrUnavailable
		}
		sum := sha256.Sum256(raw)
		read := t.Annotations != nil && t.Annotations.ReadOnlyHint && (t.Annotations.DestructiveHint == nil || !*t.Annotations.DestructiveHint)
		r.Tools = append(r.Tools, Tool{Name: t.Name, Schema: schema, Description: clip(t.Description, 600), Fingerprint: hex.EncodeToString(sum[:]), Read: read})
	}
	return r, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// Recheck approval and settings after discovery, immediately before dispatch.
// Once sent, an error is ambiguous. No replay, including across reconnects.
func (r *Remote) Invoke(ctx context.Context, name, fingerprint, args string, permit func() bool) (string, error) {
	if !slices.ContainsFunc(r.Tools, func(t Tool) bool { return t.Name == name && (fingerprint == "" || t.Fingerprint == fingerprint) }) || !permit() {
		return "", ErrUnavailable
	}
	params := &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)}
	out, err := r.session.CallTool(ctx, params)
	if err != nil || out == nil || out.IsError {
		return "", r.transport.unavailable(err)
	}
	if out.NeedsInput() || len(out.InputRequests) != 0 || out.RequestState != "" {
		return "", ErrUnavailable
	}
	if out.StructuredContent != nil {
		data, err := json.Marshal(out.StructuredContent)
		if err != nil || len(data) > 48<<10 {
			return "", ErrUnavailable
		}
		return string(data), nil
	}
	var parts []string
	for _, item := range out.Content {
		if t, ok := item.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return clip(strings.Join(parts, "\n"), 48<<10), nil
}
