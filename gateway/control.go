package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/setup"
)

// Client is used by the API only. The separate worker tool lane never
// accepts owner decisions or permission changes.
type Client struct{ Bus transport }

func (c Client) Groups(ctx context.Context) (jsontext.Value, error) {
	return rpc[jsontext.Value](ctx, c.Bus, bus.Control, "groups", nil, 5*time.Second)
}
func (c Client) FirstReview(ctx context.Context) (map[string]string, error) {
	return rpc[map[string]string](ctx, c.Bus, bus.Control, "first", nil, 5*time.Second)
}
func (c Client) Apps(ctx context.Context) (*integration.AppCatalog, error) {
	return rpc[*integration.AppCatalog](ctx, c.Bus, bus.Control, "apps", nil, 4*time.Second)
}
func (c Client) Prompts(ctx context.Context) ([]integration.Prompt, error) {
	return rpc[[]integration.Prompt](ctx, c.Bus, bus.Control, "prompts", nil, 2*time.Second)
}

// decided carries a refusal as data. The lane itself only knows conflicts and
// failures, and a failure must stay the case where something may have run.
type decided struct {
	Refused  string                      `json:",omitempty"`
	Prompt   integration.Prompt          `json:",omitzero"`
	Outcomes []integration.PromptOutcome `json:",omitempty"`
}

var refusals = map[string]error{"gone": integration.ErrPromptGone, "changed": integration.ErrPromptChanged, "invalid": integration.ErrPromptInvalid}

func (c Client) Prompt(ctx context.Context, id string) (integration.Prompt, error) {
	out, err := rpc[decided](ctx, c.Bus, bus.Control, "prompt", id, 5*time.Second)
	if err == nil {
		err = refusals[out.Refused]
	}
	return out.Prompt, err
}
func (c Client) Decide(ctx context.Context, decisions []integration.PromptDecision) ([]integration.PromptOutcome, error) {
	out, err := rpc[decided](ctx, c.Bus, bus.Control, "decide", decisions, 46*time.Second)
	if err == nil {
		err = refusals[out.Refused]
	}
	return out.Outcomes, err
}
func refuse(out decided, err error) ([]byte, error) {
	for name, known := range refusals {
		if errors.Is(err, known) {
			return json.Marshal(decided{Refused: name})
		}
	}
	return reply(out, err)
}
func (c Client) Discard(ctx context.Context, id string) {
	// The cancellation transaction has already removed the SQL receipt.
	_, _ = rpc[struct{}](ctx, c.Bus, bus.Control, "discard", id, 2*time.Second)
}

type requestFrame struct {
	Method, Path, Query, Host string
	TLS                       bool
	Header                    http.Header
	Body                      []byte
}
type responseFrame struct {
	Status int
	Fields http.Header
	Body   []byte
}

func (r *responseFrame) Header() http.Header { return r.Fields }
func (r *responseFrame) WriteHeader(status int) {
	if r.Status == 0 {
		r.Status = status
	}
}
func (r *responseFrame) Write(data []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	r.Body = append(r.Body, data...)
	return len(data), nil
}

func (c Client) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit := int64(96 << 10)
	if strings.HasPrefix(r.URL.Path, "/v1/hooks/") {
		limit = 2 << 20
	}
	if r.URL.Path == "/v1/settings/home" {
		limit = homeBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	// Neither a web session nor a device bearer may cross this boundary.
	header := make(http.Header)
	for _, key := range []string{"Content-Type", "Origin", "X-GitHub-Event", "X-Hub-Signature-256", "Linear-Signature", "X-Notion-Signature", "X-Goog-Channel-Id", "X-Goog-Channel-Token", "X-Goog-Resource-Id", "X-Goog-Resource-State"} {
		for _, value := range r.Header.Values(key) {
			header.Add(key, value)
		}
	}
	if cookie, e := r.Cookie("wb_link"); e == nil && strings.HasPrefix(r.URL.Path, "/oauth/") {
		header.Set("Cookie", cookie.String())
	}
	req := requestFrame{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Host, r.TLS != nil, header, body}
	// A batch approval can run for 45 seconds. Keep the API response
	// writable until its bounded gateway request has settled.
	const timeout = 46 * time.Second
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + time.Second))
	out, err := rpc[responseFrame](r.Context(), c.Bus, bus.Control, "http", req, timeout)
	if err != nil || out.Status < 200 || out.Status > 599 || r.Context().Err() != nil {
		w.WriteHeader(503)
		return
	}
	for _, key := range []string{"Content-Type", "Location", "Set-Cookie"} {
		if values := out.Fields.Values(key); len(values) > 0 {
			w.Header()[key] = values
		}
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

func (s *Service) ControlHandler() bus.Handler {
	mux := s.handler()
	return func(ctx context.Context, op string, data []byte) ([]byte, error) {
		switch op {
		case "apps":
			return reply(s.LinkedApps())
		case "prompts":
			return json.Marshal(s.Prompts())
		case "prompt":
			var id string
			if json.Unmarshal(data, &id) != nil {
				return nil, errDenied
			}
			v, err := s.Prompt(id)
			return refuse(decided{Prompt: v}, err)
		case "decide":
			var in []integration.PromptDecision
			if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil {
				return refuse(decided{}, integration.ErrPromptInvalid)
			}
			out, err := s.Decide(ctx, in)
			return refuse(decided{Outcomes: out}, err)
		case "discard":
			var id string
			if json.Unmarshal(data, &id) != nil || !integration.ValidID(id) {
				return nil, errDenied
			}
			s.DiscardPendingReview(id)
			return json.Marshal(struct{}{})
		case "setup":
			return reply(s.apps.files.Groups(ctx))
		case "change-setup":
			var in setup.Change
			if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil {
				return nil, errDenied
			}
			return json.Marshal(s.apps.files.Change(ctx, in))
		case "groups":
			return s.Groups(ctx)
		case "first":
			return reply(s.FirstReview(ctx))
		case "http":
			var in requestFrame
			if json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil {
				return nil, errDenied
			}
			path, err := url.PathUnescape(in.Path)
			if err != nil {
				return nil, err
			}
			req := &http.Request{Method: in.Method, URL: &url.URL{Path: path, RawPath: in.Path, RawQuery: in.Query}, Host: in.Host, Header: in.Header, Body: io.NopCloser(bytes.NewReader(in.Body)), ContentLength: int64(len(in.Body))}
			if in.TLS {
				req.TLS = &tls.ConnectionState{}
			}
			out := responseFrame{Fields: make(http.Header)}
			mux.ServeHTTP(&out, req.WithContext(ctx))
			out.WriteHeader(http.StatusOK)
			return json.Marshal(out)
		default:
			return nil, errDenied
		}
	}
}
