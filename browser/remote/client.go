// Package remote lets the worker use the browser service.
package remote

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/turn"
)

// Client lets the worker act in the browser for one run at a time. The service
// keeps the runs apart and refuses what only the owner may do.
type Client struct {
	url, token string
	http       *http.Client
}

func New(address, token string) *Client {
	return &Client{url: strings.TrimSuffix(address, "/"), token: token, http: &http.Client{Timeout: 60 * time.Second}}
}

type Box struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Step is the service's own record of an action.
type Step struct {
	Window string    `json:"window"`
	N      int       `json:"n"`
	Kind   string    `json:"kind"`
	State  string    `json:"state"`
	Label  string    `json:"label"`
	Box    *Box      `json:"box,omitempty"`
	Tab    string    `json:"tab"`
	At     time.Time `json:"at"`
}

// TabStep is what happened in one of several tabs.
type TabStep struct {
	URL     string `json:"url"`
	Step    *Step  `json:"step"`
	Picture []byte `json:"picture"`
}

type Reply struct {
	Window  string `json:"window"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Page    string `json:"page"`
	Clipped bool   `json:"clipped"`
	// Note says what else happened, such as a new tab. The service writes it.
	Note    string `json:"note"`
	Image   []byte `json:"image"`
	Step    *Step  `json:"step"`
	Picture []byte `json:"picture"`
	// Tabs, Pages and Steps are only set if the job has or opened several tabs.
	Tabs  []turn.BrowserTab  `json:"tabs"`
	Pages []turn.BrowserPage `json:"pages"`
	Steps []TabStep          `json:"steps"`
	// Private means that the pages of this job can show details of the owner.
	Private bool `json:"private"`
	// Form waits for the owner now. A status has only its ID, as asks, because
	// one field with two shapes makes the whole reply unreadable.
	Form *agenttools.BrowserForm `json:"form"`
	Asks string                  `json:"asks"`
	// Only for a status request.
	Open   bool   `json:"open"`
	Driver string `json:"driver"`
	// Refused says in words for the agent why nothing happened.
	Refused string `json:"error"`
	// Taken means that the owner controls the window now.
	Taken bool `json:"taken"`
}

var ErrUnavailable = errors.New("browser service unavailable")

// Do sends one action. An error leaves open whether it happened, so callers
// never repeat it. They look at the page instead.
func (c *Client) Do(ctx context.Context, run string, a turn.BrowserAction) (Reply, error) {
	var out Reply
	status, err := c.post(ctx, "/v1/agent", struct {
		Run string `json:"run"`
		turn.BrowserAction
	}{run, a}, &out)
	if err == nil && status == http.StatusConflict && out.Refused == "" {
		err = ErrUnavailable
	}
	return out, err
}

// Sent says what became of a form.
type Sent struct {
	// State is sent, unsure, changed, gone or problem.
	State   string `json:"state"`
	Message string `json:"message"`
	URL     string `json:"url"`
	Private bool   `json:"private"`
	Step    *Step  `json:"step"`
	Picture []byte `json:"picture"`
}

// Send passes on what the owner entered. Only the API calls it. The values are
// raw JSON, so nothing on the way has to look at them.
func (c *Client) Send(ctx context.Context, run, form string, values jsontext.Value) (Sent, error) {
	var out Sent
	_, err := c.post(ctx, "/v1/form", struct {
		Run    string         `json:"run"`
		Form   string         `json:"form"`
		Values jsontext.Value `json:"values"`
	}{run, form, values}, &out)
	if err == nil && !slices.Contains([]string{"sent", "unsure", "changed", "gone", "problem"}, out.State) {
		err = ErrUnavailable
	}
	return out, err
}

func (c *Client) post(ctx context.Context, path string, in, out any) (int, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusConflict || json.UnmarshalRead(io.LimitReader(res.Body, 6<<20), out) != nil {
		return 0, ErrUnavailable
	}
	return res.StatusCode, nil
}
