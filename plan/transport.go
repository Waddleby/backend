package plan

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"waddleby.local/waddleby/turn"
)

const model = "gpt-6.3-astra"

type obj = map[string]any
type usage struct {
	Input   int64 `json:"input_tokens"`
	Output  int64 `json:"output_tokens"`
	Total   int64 `json:"total_tokens"`
	Details struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	Spent struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}
type item struct {
	ID                                              string
	Action                                          json.RawMessage
	Type, Name, Namespace, Arguments, Status, Phase string
	CallID                                          string `json:"call_id"`
	Content                                         []struct{ Type, Text string }
}
type response struct {
	firstOutput       time.Time
	ID, Status, Model string
	Tier              string `json:"service_tier"`
	Usage             usage
	Output            []json.RawMessage
	Error             problem
}

// Failed responses may carry billable usage. Keep their metadata without
// returning content, tool calls or a continuation ID.
func (r response) measurements() response {
	return response{Model: r.Model, Tier: r.Tier, Usage: r.Usage}
}

type problem struct {
	Code, Param string
	// Undocumented, so accept any type.
	ResetsAt any `json:"resets_at"`
	ResetsIn any `json:"resets_in_seconds"`
}

var safe = regexp.MustCompile(`^[a-zA-Z0-9_.\[\]-]{1,90}$`)

func info(s string) string {
	if safe.MatchString(s) {
		return s
	}
	return "unknown"
}

type providerFailure struct {
	status      int
	code, param string
	until       time.Time
	final       bool // The provider asked not to send this again.
}

func (e *providerFailure) Error() string {
	return fmt.Sprintf("provider %d (%s, %s)", e.status, e.code, e.param)
}

// Is marks an explicit provider response apart from a broken connection.
func (e *providerFailure) Is(target error) bool { return target == turn.ErrProvider }

// passing is a refusal that OpenAI says to try again after a moment, and not
// later than someone on the phone would wait. A socket reports it as an event,
// so the code counts and not only the HTTP status.
// https://developers.openai.com/api/docs/guides/error-codes
func (e *providerFailure) passing() bool {
	if e.final || time.Until(e.until) > turn.CallPause {
		return false
	}
	switch e.code {
	case "server_is_overloaded", "slow_down", "rate_limit_exceeded", "server_error",
		"subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable",
		// The connection was too old for another request.
		"websocket_connection_limit_reached":
		return true
	}
	return e.status == http.StatusServiceUnavailable
}

func (p problem) fail(status int, header http.Header) error {
	return &providerFailure{status, info(p.Code), info(p.Param), p.until(header, time.Now()), header.Get("X-Should-Retry") == "false"}
}

// Provider messages may contain request data. Only report fixed categories.
func researchFailure(err error) string {
	if e, ok := errors.AsType[*providerFailure](err); ok {
		switch e.code {
		case "rate_limit_exceeded", "subscription_sharing_usage_limit_exceeded", "insufficient_quota", "invalid_request_error", "server_error", "unsupported_parameter", "model_not_found":
			return e.code
		}
		return fmt.Sprintf("provider_%d", e.status)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	switch err.Error() {
	case "WS send failed", "WS disconnected", "connection to Responses failed", "stream ended before completion", "missing completion or usage", "invalid stream event", "unexpected output item", "missing output item":
		return err.Error()
	}
	return "transport_or_stream"
}
func failure(res *http.Response) error {
	var b struct{ Error problem }
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<18)).Decode(&b); err != nil {
		return problem{}.fail(res.StatusCode, res.Header)
	}
	return b.Error.fail(res.StatusCode, res.Header)
}
func (a *connection) models(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", api+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token.Access)
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("catalog connection failed")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return nil, failure(res)
	}
	var catalog struct {
		Models []struct{ Slug, Visibility string }
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&catalog) != nil {
		return nil, errors.New("invalid catalog")
	}
	var names []string
	for _, m := range catalog.Models {
		if m.Visibility == "list" && safe.MatchString(m.Slug) {
			names = append(names, m.Slug)
		}
	}
	return names, nil
}

func message(s string) obj { return obj{"type": "message", "role": "user", "content": s} }

type transport func(context.Context, obj, func(string) error) (response, error)

// Some streams send individual completed items followed by a compact final
// response. Keep one copy of each completed item, never deltas as final data.
type assembler struct {
	firstOutput time.Time
	items       map[int]json.RawMessage
	skip        map[int]bool
	size        int
}

func (a *assembler) accept(b []byte, emit func(string) error) (response, bool, error) {
	var part struct {
		Type, Delta string
		Index       int `json:"output_index"`
		Item        json.RawMessage
		Response    response
		Error       problem
		Code, Param string
	}
	if json.Unmarshal(b, &part) != nil {
		return response{}, false, errors.New("invalid stream event")
	}
	// Tool and background output is never forwarded to the preview callback.
	if a.firstOutput.IsZero() {
		switch part.Type {
		case "response.output_item.added", "response.output_item.done", "response.output_text.delta", "response.function_call_arguments.delta":
			a.firstOutput = time.Now()
		}
	}
	if part.Type == "response.output_item.added" {
		var it item
		if json.Unmarshal(part.Item, &it) != nil {
			return response{}, false, errors.New("invalid added item")
		}
		if it.Type != "message" || it.Phase == "commentary" {
			if a.skip == nil {
				a.skip = map[int]bool{}
			}
			a.skip[part.Index] = true
		}
	}
	if a.skip[part.Index] {
		emit = nil
	}
	if part.Type == "response.output_item.done" {
		if a.items == nil {
			a.items = make(map[int]json.RawMessage)
		}
		a.size += len(part.Item)
		if part.Index < 0 || part.Index > 4095 || a.items[part.Index] != nil || len(part.Item) == 0 || a.size > 32<<20 {
			return response{}, false, errors.New("unexpected output item")
		}
		a.items[part.Index] = part.Item
		return response{}, false, nil
	}
	switch part.Type {
	case "response.output_text.delta":
		if emit != nil && part.Delta != "" {
			if err := emit(part.Delta); err != nil {
				return response{}, false, err
			}
		}
	case "response.completed":
		if part.Response.Status != "completed" || part.Response.Usage.Total <= 0 || part.Response.ID == "" {
			return part.Response.measurements(), false, errors.New("missing completion or usage")
		}
		return a.complete(part.Response)
	case "response.failed", "response.incomplete", "response.cancelled":
		if part.Type != "response.failed" && part.Response.Error.Code == "" {
			// This answer ended early. The provider itself works.
			part.Response.Error.Code = "incomplete"
		}
		return part.Response.measurements(), false, part.Response.Error.fail(200, nil)
	case "error":
		if part.Error.Code == "" {
			part.Error.Code, part.Error.Param = part.Code, part.Param
		}
		return part.Response.measurements(), false, part.Error.fail(200, nil)
	}
	return response{}, false, nil
}

func (a *assembler) complete(r response) (response, bool, error) {
	if len(r.Output) == 0 && len(a.items) > 0 {
		for i := 0; i < len(a.items); i++ {
			if a.items[i] == nil {
				return r.measurements(), false, errors.New("missing output item")
			}
			r.Output = append(r.Output, a.items[i])
		}
	}
	return r, true, nil
}

func stream(r io.Reader, emit func(string) error) (response, error) {
	var assembled assembler
	s := bufio.NewScanner(io.LimitReader(r, 64<<20))
	s.Buffer(nil, 4<<20)
	var data []string
	for s.Scan() {
		line := s.Text()
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(line[5:], " "))
			continue
		}
		if line != "" || len(data) == 0 {
			continue
		}
		b := strings.Join(data, "\n")
		data = nil
		if b == "[DONE]" {
			break
		}
		ans, done, err := assembled.accept([]byte(b), emit)
		if err != nil || done {
			ans.firstOutput = assembled.firstOutput
			return ans, err
		}
	}
	return response{firstOutput: assembled.firstOutput}, lost("stream ended before completion")
}
func (a *connection) send(ctx context.Context, p obj, emit func(string) error) (response, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", api+"/responses", bytes.NewReader(data))
	if err != nil {
		return response{}, err
	}
	req.Header = a.headers()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	// The client's own timeout would also end a long stream.
	sender := client
	if _, limited := ctx.Deadline(); !limited {
		untimed := *client
		untimed.Timeout = 0
		sender = &untimed
	}
	res, err := sender.Do(req)
	if err != nil {
		if unsent(err) {
			return response{}, refusal{errors.New("connection to Responses failed"), turn.Outage}
		}
		return response{}, lost("connection to Responses failed")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return response{}, failure(res)
	}
	return stream(res.Body, emit)
}
func (r response) text() string {
	var text strings.Builder
	for _, v := range r.Output {
		var it item
		if json.Unmarshal(v, &it) == nil && it.Type == "message" && it.Phase != "commentary" {
			for _, c := range it.Content {
				if c.Type == "output_text" {
					text.WriteString(c.Text)
				}
			}
		}
	}
	return strings.TrimSpace(text.String())
}
