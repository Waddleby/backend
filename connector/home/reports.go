package home

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"time"

	"waddleby.local/waddleby/agenttools"
)

// The live stream leaves out reports that repeat the same value. A watch for a
// silent sensor needs exactly those, so ask for the few devices that have one.
const reportsEvery = time.Minute

// Caller holds the lock on w.
func (w *watchBuffer) silent() []string {
	var out []string
	for id, exprs := range w.predicates {
		if slices.ContainsFunc(exprs, func(expr string) bool { return agenttools.StaleAfter(expr) > 0 }) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out[:min(len(out), 100)]
}

// Reports returns when each device last reported. A zero time means Home
// Assistant doesn't say. A device it could not ask about is left out, so an
// outage never looks like a silent sensor.
func (c *Client) reports(ctx context.Context, devices []string) map[string]time.Time {
	out := map[string]time.Time{}
	for _, id := range devices {
		if !c.visible[id] {
			continue
		}
		at, ok := c.reported(ctx, id)
		if ok {
			out[id] = at
		}
	}
	return out
}

func (c *Client) reported(ctx context.Context, id string) (time.Time, bool) {
	var state struct {
		ID       string    `json:"entity_id"`
		Reported time.Time `json:"last_reported"`
	}
	if c.plainState(ctx, id, &state) != nil || state.ID != id {
		return time.Time{}, false
	}
	return state.Reported, true
}

// plainPause limits how often a refused request is tried again, since each can
// count as a failed login. Tests wait less.
var plainPause = 15 * time.Minute

// plainState asks for one entity outside the socket. A proxy can refuse this
// while the socket works, so a refusal only pauses these requests.
func (c *Client) plainState(ctx context.Context, id string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if c.refused.Load() || time.Now().UnixNano() < c.paused.Load() {
		return ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/states/"+id, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	res, err := c.http.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusUnauthorized {
		c.paused.Store(time.Now().Add(plainPause).UnixNano())
	}
	if res.StatusCode != http.StatusOK || json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), out) != nil {
		return ErrUnavailable
	}
	return nil
}
