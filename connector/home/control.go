package home

import (
	"context"
	"encoding/json/v2"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
)

func (c *Client) parse(raw string) (agenttools.HomeAction, map[string]any, error) {
	return agenttools.ParseHomeAction(raw, func(id string) bool { return c.control[id] })
}

// Device describes the current state for an approval card.
type Device struct{ ID, Name, State, Class string }

// Propose checks an action against the live device before the owner sees it.
func (c *Client) Propose(raw string) (Device, error) {
	a, data, err := c.parse(raw)
	if err != nil {
		return Device{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.live[a.Device]
	if !available(s.value) {
		return Device{}, ErrUnavailable
	}
	if !c.services.allows(a.Proposal(), data) {
		return Device{}, ErrRequest
	}
	return Device{ID: a.Device, Name: s.label(c.labels[a.Device]), State: s.value, Class: s.class}, nil
}

func (c *Client) prepare(ctx context.Context, device string) (*session, states, catalog, error) {
	s, err := c.dial(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	services := catalog{}
	err = s.call(ctx, "get_services", nil, &services)
	var m states
	if err == nil {
		m, err = s.subscribe(ctx, []string{device})
	}
	if err == nil && !available(m[device].value) {
		err = ErrChanged
	}
	if err != nil {
		s.close()
		return nil, nil, nil, err
	}
	return s, m, services, nil
}

// Control runs an approved action once. The caller has consumed the
// approval. state is the value the owner saw. permit is asked again right
// before the request leaves. A lost answer is reported as unknown and never
// sent again.
func (c *Client) Control(ctx context.Context, raw, state string, permit func() bool) connector.Receipt {
	failed := func(reason string) connector.Receipt {
		return connector.Receipt{Outcome: "failed", Reason: reason}
	}
	a, data, err := c.parse(raw)
	if err != nil {
		return failed("unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	s, m, services, err := c.prepare(ctx, a.Device)
	if err == ErrChanged {
		return failed("changed")
	}
	if err != nil || !services.allows(a.Proposal(), data) {
		if err == nil {
			s.close()
		}
		return failed("unavailable")
	}
	defer s.close()
	before := m[a.Device]
	// Attributes such as a measured temperature change all the time. Only a
	// different state makes the approval stale.
	if before.value != state {
		return failed("changed")
	}
	domain, _, _ := strings.Cut(a.Device, ".")
	c.echo.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			c.echo.Unlock()
		}
	}
	defer unlock()
	if ctx.Err() != nil || permit == nil || !permit() {
		return failed("unavailable")
	}
	id, err := s.request(ctx, "call_service", map[string]any{"domain": domain, "service": a.Action, "target": map[string]string{"entity_id": a.Device}, "service_data": data})
	if err != nil {
		return connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
	}
	for {
		f, err := s.read(ctx)
		if err != nil {
			return connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
		}
		if f.Type == "event" && f.ID == s.subscription {
			var d delta
			if json.Unmarshal(f.Event, &d) == nil {
				m.apply(map[string]bool{a.Device: true}, d, nil)
			}
			continue
		}
		if f.ID != id || f.Type != "result" || f.Success == nil {
			return connector.Receipt{Outcome: "unknown", Reason: "unconfirmed"}
		}
		if !*f.Success {
			return failed("rejected")
		}
		var result struct {
			Context struct {
				ID string `json:"id"`
			} `json:"context"`
		}
		_ = json.Unmarshal(f.Result, &result)
		now := time.Now()
		for key, until := range c.echo.until {
			if now.After(until) {
				delete(c.echo.until, key)
			}
		}
		if result.Context.ID != "" {
			c.echo.until[result.Context.ID] = now.Add(time.Minute)
		}
		unlock()
		return s.verify(ctx, a.Device, m, before, a.Action, data)
	}
}

// Choice is one device the owner can share. The picker is the only place
// that sees devices outside the selection.
type Choice struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	Area       string `json:"area,omitempty"`
	Class      string `json:"class,omitempty"`
	Diagnostic bool   `json:"diagnostic,omitzero"`
	Hidden     bool   `json:"hidden,omitzero"`
	// Actions is true if Home Assistant offers actions for this device.
	Actions bool `json:"actions,omitzero"`
}

// Choices lists every device the token can see, for the owner's picker. admin
// tells whether the token belongs to an administrator.
func (c *Client) Choices(ctx context.Context) (list []Choice, admin bool, err error) {
	s, err := c.dial(ctx)
	if err != nil {
		return nil, false, err
	}
	defer s.close()
	labels, err := s.registry(ctx)
	if err != nil {
		return nil, false, err
	}
	services := catalog{}
	if err := optional(s.call(ctx, "get_services", nil, &services)); err != nil {
		return nil, false, err
	}
	var current []struct {
		ID         string `json:"entity_id"`
		Attributes struct {
			Name  string `json:"friendly_name"`
			Class string `json:"device_class"`
		} `json:"attributes"`
	}
	if err := s.call(ctx, "get_states", nil, &current); err != nil {
		return nil, false, err
	}
	actions := map[string]bool{}
	for domain := range services {
		actions[domain] = len(services.actions(domain+".entity")) > 0
	}
	out := make([]Choice, 0, len(current))
	for _, e := range current {
		if !ValidDevice(e.ID) {
			continue
		}
		l := labels[e.ID]
		name := e.Attributes.Name
		if name == "" {
			name = l.name
		}
		domain, _, _ := strings.Cut(e.ID, ".")
		out = append(out, Choice{ID: e.ID, Name: short(name), Area: short(l.area), Class: short(e.Attributes.Class), Diagnostic: l.category != "", Hidden: l.hidden, Actions: actions[domain]})
	}
	return out, s.admin, nil
}

func short(s string) string {
	if r := []rune(s); len(r) > 100 {
		return string(r[:100])
	}
	return s
}
