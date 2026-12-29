package home

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"reflect"
	"slices"
	"time"
)

// errMoved ends a session whose devices have to be read again.
var errMoved = errors.New("the devices of the home changed")

// A scope is what Pip may see and change. It never changes itself, so a
// reader always gets one consistent answer.
type scope struct {
	visible, control map[string]bool
	// devices lists the visible ones, technical entities last.
	devices []string
	// known holds every entity the scope decided about.
	known  map[string]bool
	labels map[string]label
	// except are the exceptions this scope follows.
	except []Exception
	// review means that something is hidden only because it may belong to what
	// the owner left out. They have to look at it.
	review bool
}

// scope is empty while the devices of a whole home are not known.
func (c *Client) scope() *scope {
	if s := c.shared.Load(); s != nil {
		return s
	}
	return &scope{}
}

func (c *Client) sees(id string) bool     { return c.scope().visible[id] }
func (c *Client) controls(id string) bool { return c.scope().control[id] }

// NeedsReview reports that something waits for the owner's decision.
func (c *Client) NeedsReview() bool { return c.scope().review }

// ready refuses a request while nobody can tell which devices are left out. A
// request that takes a while compares the scope again before it answers.
func (c *Client) ready() (*scope, error) {
	s := c.shared.Load()
	if s == nil {
		return nil, ErrUnavailable
	}
	return s, nil
}

// open subscribes to the shared devices and returns their current states.
func (c *Client) open(ctx context.Context, s *session) (*scope, states, error) {
	if !c.cfg.All {
		picked := *c.scope()
		picked.devices = slices.Sorted(maps.Keys(picked.visible))
		var err error
		if picked.labels, err = s.registry(ctx); err != nil {
			return nil, nil, err
		}
		m, err := s.subscribe(ctx, picked.devices)
		return &picked, m, err
	}
	// Home Assistant sends everything in order on one connection. Without news
	// from the registry until its lists arrived, they fit the states.
	for _, kind := range []string{"entity", "device", "area"} {
		s.registries = append(s.registries, s.id+1)
		if err := s.call(ctx, "subscribe_events", map[string]any{"event_type": kind + "_registry_updated"}, nil); err != nil {
			return nil, nil, err
		}
	}
	s.subscription = s.id + 1
	if err := s.call(ctx, "subscribe_entities", nil, nil); err != nil {
		return nil, nil, err
	}
	all, err := s.next(ctx)
	if err != nil {
		return nil, nil, err
	}
	r, err := s.rooms(ctx)
	if err != nil {
		return nil, nil, err
	}
	if all.moved != nil || slices.ContainsFunc(s.early, func(d delta) bool { return d.moved != nil }) {
		return nil, nil, errMoved
	}
	shared, err := c.decide(r, slices.Collect(maps.Keys(all.Added)))
	if err != nil {
		return nil, nil, err
	}
	c.progress.withdraw(shared)
	m := states{}
	m.apply(shared.visible, all, nil)
	c.shared.Store(shared)
	return shared, m, nil
}

// decide works out the scope from a fresh look at the registry. What the
// exceptions cover now is stored first, so it is recognized after a restart.
// Without that, nothing is shared.
func (c *Client) decide(r rooms, entities []string) (*scope, error) {
	now := r.census()
	except := now.follow(c.except)
	if !reflect.DeepEqual(except, c.except) {
		if c.cfg.Learn != nil {
			if err := c.cfg.Learn(except); err != nil {
				return nil, err
			}
		}
		c.except = except
	}
	return now.resolve(entities, except), nil
}

// look reads the registry again within a session. It returns nil if the
// registry changed at the same time, and errMoved if more than additions came
// out, because then the session has to start over.
func (c *Client) look(ctx context.Context, s *session, before *scope, present map[string]bool) (*scope, catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	entities, services := slices.Collect(maps.Keys(present)), catalog{}
	if err := s.call(ctx, "get_services", nil, &services); err != nil {
		return nil, nil, err
	}
	r, err := s.rooms(ctx)
	if err != nil {
		return nil, nil, err
	}
	if slices.ContainsFunc(s.early, func(d delta) bool { return d.moved != nil }) {
		return nil, nil, nil
	}
	next, err := c.decide(r, entities)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range entities {
		if before.known[id] && before.access(id) != next.access(id) {
			c.shared.Store(nil)
			return nil, nil, errMoved
		}
	}
	return next, services, nil
}

// hidden picks those that are left out now. Without a decision about the whole
// home that is everything the owner did not pick.
func (s *scope) hidden(ids []string) (out []string) {
	for _, id := range ids {
		if !s.visible[id] && (s.known == nil || s.known[id] || slices.ContainsFunc(s.except, func(e Exception) bool { _, ok := e.Entities[id]; return ok || e.ID == id })) {
			out = append(out, id)
		}
	}
	return out
}

// A movement is one change of Home Assistant's registry.
type movement struct {
	Kind string `json:"event_type"`
	Data struct {
		Action  string                    `json:"action"`
		Entity  string                    `json:"entity_id"`
		Old     string                    `json:"old_entity_id"`
		Changes map[string]jsontext.Value `json:"changes"`
	} `json:"data"`
}

func (m movement) changes(fields ...string) bool {
	return slices.ContainsFunc(fields, func(f string) bool { _, ok := m.Data.Changes[f]; return ok })
}

// outdated reports whether an update can hide something that is shared now, or
// only adds to the home. Anything unknown stays invisible until the next look.
func (s *scope) outdated(d delta, limited bool) (hides, news bool) {
	if d.moved == nil {
		for id := range d.Added {
			news = news || !s.known[id]
		}
		return false, news
	}
	m := *d.moved
	switch m.Kind + " " + m.Data.Action {
	case "entity_registry_updated create":
		return limited && s.visible[m.Data.Entity], true
	case "entity_registry_updated update":
		if m.changes("entity_id", "device_id", "area_id") {
			return limited && (s.visible[m.Data.Entity] || s.visible[m.Data.Old]), true
		}
		return false, m.changes("entity_category", "hidden_by")
	case "device_registry_updated create":
		return limited, false // it can be hardware that is already known
	case "device_registry_updated update":
		moved := m.changes("area_id", "parent_device_id", "connections", "identifiers")
		return limited && moved, moved
	case "area_registry_updated remove":
		return limited, true
	case "area_registry_updated update":
		return false, true
	}
	return false, false
}
