// Package t3code reads coding threads from a T3 Code server the owner linked.
// It uses the server's MCP endpoint for outside agents with read-only access.
package t3code

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ID names the service. A linked server is t3code_ and 16 hex digits.
const ID = "t3code"

var (
	ErrConfig      = errors.New("invalid T3 Code address")
	ErrSignIn      = errors.New("rejected T3 Code sign-in")
	ErrAccess      = errors.New("sign-in allows more than reading")
	ErrUnavailable = errors.New("cannot reach T3 Code")
	ErrRequest     = errors.New("request refused by T3 Code")
)

// One request needs no session. The server answers this revision statelessly.
const revision = "2026-07-28"

const bodyLimit = 2 << 20

var direct = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type Client struct{ origin, token string }

// Origin accepts the address of the server or of its MCP endpoint, and is
// empty for anything else. T3 Code signs in outside agents only over HTTPS or
// on the same computer.
func Origin(address string) string {
	raw := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(address), "/"), "/mcp")
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || len(u.Host) > 200 || u.User != nil || u.Path != "" || strings.ContainsAny(raw, "?#") {
		return ""
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}

func New(address, token string) (*Client, error) {
	origin := Origin(address)
	if origin == "" || token == "" || strings.ContainsAny(token, " \r\n\t") {
		return nil, ErrConfig
	}
	return &Client{origin, token}, nil
}

type failure struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// call sends one MCP request. name repeats the target in a header, which the
// server compares with the body.
func (c *Client) call(ctx context.Context, method, name string, params map[string]any, out any) error {
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    revision,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{"extensions": map[string]any{"io.modelcontextprotocol/events": map[string]any{}}},
		"io.modelcontextprotocol/clientInfo":         map[string]string{"name": "Waddleby", "version": "1"},
	}
	params["name"] = name
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return ErrRequest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/mcp", bytes.NewReader(body))
	if err != nil {
		return ErrConfig
	}
	for key, value := range map[string]string{"Authorization": "Bearer " + c.token, "Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Method": method, "Mcp-Name": name, "Mcp-Protocol-Version": revision} {
		req.Header.Set(key, value)
	}
	res, err := direct.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, bodyLimit+1))
	switch {
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return ErrSignIn
	case err != nil || len(raw) > bodyLimit || res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests || res.StatusCode/100 == 3 || res.StatusCode == http.StatusNotFound:
		return ErrUnavailable
	}
	if kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); kind == "text/event-stream" {
		raw = lastEvent(raw)
	}
	var reply struct {
		Result jsontext.Value `json:"result"`
		Error  *failure       `json:"error"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return ErrUnavailable
	}
	if reply.Error != nil || res.StatusCode != http.StatusOK || len(reply.Result) == 0 {
		return ErrRequest
	}
	if json.Unmarshal(reply.Result, out) != nil {
		return ErrUnavailable
	}
	return nil
}

// A server may answer a single request with a short event stream.
func lastEvent(raw []byte) []byte {
	var last []byte
	for line := range bytes.Lines(raw) {
		if data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			last = data
		}
	}
	return last
}

func (c *Client) tool(ctx context.Context, name string, args map[string]any, out any) error {
	var result struct {
		Failed  bool           `json:"isError"`
		Content jsontext.Value `json:"structuredContent"`
	}
	if err := c.call(ctx, "tools/call", name, map[string]any{"arguments": args}, &result); err != nil {
		return err
	}
	if result.Failed || len(result.Content) == 0 {
		return ErrRequest
	}
	if json.Unmarshal(result.Content, out) != nil {
		return ErrUnavailable
	}
	return nil
}

// Server identifies the linked computer.
type Server struct {
	ID    string `json:"environmentId"`
	Label string `json:"label"`
}

func (c *Client) Server(ctx context.Context) (Server, error) {
	var s Server
	err := c.tool(ctx, "t3_environment_read", map[string]any{}, &s)
	if err == nil && s.ID == "" {
		err = ErrUnavailable
	}
	return s, err
}

type Project struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Projects lists every project, for the owner's picker.
func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	var out []Project
	for cursor := 0; ; {
		var page struct {
			Projects []struct {
				Project
				Archived *string `json:"archivedAt"`
				Deleted  *string `json:"deletedAt"`
			} `json:"projects"`
			Next *int `json:"nextCursor"`
		}
		if err := c.tool(ctx, "t3_project_list", map[string]any{"cursor": cursor, "limit": 100}, &page); err != nil {
			return nil, err
		}
		for _, p := range page.Projects {
			if p.Archived == nil && p.Deleted == nil && ValidID(p.ID) {
				out = append(out, Project{p.ID, line(p.Title, 100)})
			}
		}
		if page.Next == nil || *page.Next <= cursor || len(out) >= ProjectLimit {
			return out[:min(len(out), ProjectLimit)], nil
		}
		cursor = *page.Next
	}
}
