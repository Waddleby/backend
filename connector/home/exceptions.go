package home

import (
	"cmp"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"waddleby.local/waddleby/agenttools"
)

// EntityLimit bounds a home that is shared as a whole. Technical entities
// beyond it are left out first.
const EntityLimit = 10_000

// What an Exception can leave out.
const (
	KindArea   = "area"
	KindDevice = "device"
	KindEntity = "entity"

	// AccessNone hides something. AccessRead only rules out changes to it.
	AccessNone = "none"
	AccessRead = "read"
)

// An Exception limits one part of a home that is shared as a whole, with what
// belongs to it now and later.
//
// Home Assistant's registry changes, and an ID can come to mean something
// else. One rule covers that: whatever is not certain to be outside every
// exception stays hidden until the owner has looked at it. So an exception
// remembers what it covered at every look, and what existed at that time.
type Exception struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"` // of the area or device, or the entity ID
	Access string `json:"access"`
	Name   string `json:"name,omitempty"`
	// Registry is the permanent ID of an entity, or the time of creation of an
	// area, whose ID a later area of the same name would get.
	Registry string `json:"registry,omitempty"`
	// Marks are digests of serial numbers and addresses, each with the ID of
	// the device that had it. Entities are entity IDs with their permanent ID.
	Marks    map[string]string `json:"marks,omitempty"`
	Entities map[string]string `json:"entities,omitempty"`
	// Since is the newest time of creation in the registry when the owner last
	// decided, or for a device or entity when it was last there.
	Since float64 `json:"since,omitzero"`
	// Unsure means that nobody left this out. It took the place of something
	// that was.
	Unsure bool `json:"unsure,omitzero"`
}

func (e Exception) Valid() bool {
	return (e.Kind == KindArea || e.Kind == KindDevice || e.Kind == KindEntity && ValidDevice(e.ID)) &&
		(e.Access == AccessNone || e.Access == AccessRead) && agenttools.Text(e.ID, 100)
}

// marks identify the hardware behind a registry entry.
func (d registryDevice) marks() []string {
	var out []string
	for _, pair := range slices.Concat(d.Connections, d.Identifiers) {
		out = append(out, hash(fmt.Sprint(pair))[:16])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// A place is where one entity belongs.
type place struct {
	device, registry string // the hardware and the permanent ID
	area             string // by its own entry or its device's
	// areas holds the area of the entity and those of all entries of its
	// hardware, or one empty area if there is none.
	areas []string
	// created is when the entity was added, and arrived when its hardware was.
	created, arrived float64
}

// A census says where everything in the home belongs right now. Hardware
// groups the devices for one physical thing under their first ID. A part
// belongs to its device, and two integrations can each register the same thing.
type census struct {
	rooms
	hardware map[string]string   // of each device
	members  map[string][]string // devices of each hardware
	marks    map[string]string   // hardware with this mark
	places   map[string]place
	entry    map[string]string // entity ID of each permanent ID
	within   map[string][]string
	newest   float64
}

func (r rooms) census() census {
	c := census{r, map[string]string{}, map[string][]string{}, map[string]string{}, map[string]place{}, map[string]string{}, map[string][]string{}, 0}
	up := map[string]string{}
	var find func(string) string
	find = func(id string) string {
		if next := up[id]; next != "" && next != id {
			up[id] = find(next)
			return up[id]
		}
		return id
	}
	join := func(a, b string) {
		if a, b = find(a), find(b); a != b {
			up[max(a, b)] = min(a, b)
		}
	}
	byID, owner := make(map[string]registryDevice, len(r.devices)), map[string]string{}
	for _, d := range r.devices {
		byID[d.ID] = d
	}
	for _, d := range r.devices {
		if _, ok := byID[d.Parent]; ok {
			join(d.ID, d.Parent)
			continue // its marks are only unique within its device
		}
		for _, mark := range d.marks() {
			if other, ok := owner[mark]; ok {
				join(d.ID, other)
			}
			owner[mark] = d.ID
		}
	}
	arrived := map[string]float64{}
	for _, d := range r.devices {
		group := find(d.ID)
		c.hardware[d.ID] = group
		c.members[group] = append(c.members[group], d.ID)
		if d.Area != "" && !slices.Contains(c.within[group], d.Area) {
			c.within[group] = append(c.within[group], d.Area)
		}
		if at, ok := arrived[group]; !ok || d.Created < at {
			arrived[group] = d.Created
		}
		c.newest = max(c.newest, d.Created)
	}
	for mark, id := range owner {
		c.marks[mark] = find(id)
	}
	for _, e := range r.entities {
		d := byID[e.Device]
		group := c.hardware[e.Device]
		p := place{device: group, registry: e.Registry, area: cmp.Or(e.Area, d.Area, byID[d.Parent].Area), created: e.Created, arrived: e.Created}
		p.areas = slices.Clone(c.within[group])
		if group != "" {
			p.arrived = arrived[group]
		}
		if e.Area != "" || len(p.areas) == 0 {
			p.areas = append(p.areas, e.Area)
		}
		c.places[e.ID] = p
		if e.Registry != "" {
			c.entry[e.Registry] = e.ID
		}
		c.newest = max(c.newest, e.Created)
	}
	return c
}

// of says where an entity belongs. Without a registry entry only its ID is known.
func (c census) of(entity string) place {
	if p, ok := c.places[entity]; ok {
		return p
	}
	return place{areas: []string{""}}
}

// A reach is what one exception covers for certain, by its own ID or because
// it is the same thing. gone means that Home Assistant no longer has it.
type reach struct {
	Exception
	areas, devices, entities map[string]bool
	gone                     bool
}

func (c census) reach(e Exception) reach {
	r := reach{e, map[string]bool{}, map[string]bool{}, map[string]bool{}, false}
	switch e.Kind {
	case KindArea:
		a, ok := c.area(e.ID)
		r.areas[e.ID] = true
		if r.gone = !ok || e.Registry != "" && a.created() != e.Registry; r.gone {
			r.areas[""] = true
		}
	case KindDevice:
		if group := c.hardware[e.ID]; group != "" {
			r.devices[group] = true
		}
		for mark := range e.Marks {
			if group := c.marks[mark]; group != "" {
				r.devices[group] = true
			}
		}
		r.gone = len(r.devices) == 0
	case KindEntity:
		r.entities[e.ID] = true
		if id := c.entry[e.Registry]; id != "" {
			r.entities[id] = true
		}
		_, registered := c.places[e.ID]
		r.gone = e.Registry != "" && c.entry[e.Registry] == "" && !registered
	}
	for id := range e.Entities {
		// An entity without a registry entry only has its ID.
		if _, registered := c.places[id]; !registered || e.Kind == KindEntity {
			r.entities[id] = true
		}
	}
	return r
}

func (r reach) covers(id string, p place) bool {
	return r.entities[id] || r.devices[p.device] || slices.ContainsFunc(p.areas, func(area string) bool { return r.areas[area] })
}

// maybe reports whether something new can belong to an exception. A new thing
// without an area can be on its way into one. After a device or entity
// disappeared, anything new can be its replacement.
func (r reach) maybe(p place) bool {
	switch r.Kind {
	case KindArea:
		return p.created > r.Since && len(p.areas) == 1 && p.areas[0] == ""
	case KindDevice:
		return r.gone && p.arrived > r.Since
	}
	return r.gone && p.created > r.Since
}

// follow updates what the exceptions remember. What took the place of
// something they covered gets an exception of its own, until the owner decides.
func (c census) follow(except []Exception) []Exception {
	out := make([]Exception, 0, len(except))
	hide := func(id string, whole bool, access string) {
		next := Exception{Kind: KindEntity, ID: id, Access: access, Unsure: true}
		if p := c.of(id); p.device != "" && whole {
			next.Kind, next.ID = KindDevice, p.device
		}
		if !slices.ContainsFunc(slices.Concat(out, except), func(e Exception) bool {
			return e.Kind != KindArea && (e.Access == access || e.Access == AccessNone) && (c.reach(e).covers(id, c.of(id)) || next.Kind == KindDevice && c.reach(e).devices[next.ID])
		}) {
			out = append(out, c.fresh(next))
		}
	}
	for _, e := range except {
		r := c.reach(e)
		e.Marks, e.Entities = maps.Clone(e.Marks), maps.Clone(e.Entities)
		if e.Kind == KindArea && !r.gone {
			now := c.fresh(e)
			for mark, device := range e.Marks {
				if _, moved := c.hardware[device]; moved && now.Marks[mark] == "" {
					delete(e.Marks, mark) // the same device, now elsewhere
				}
			}
			for id, registry := range e.Entities {
				if c.entry[registry] != "" && now.Entities[id] == "" {
					delete(e.Entities, id)
				}
			}
			e.learn(now)
		} else if !r.gone {
			e.learn(c.fresh(e))
			e.Since = c.newest
		}
		out = append(out, e)
		if e.Kind == KindEntity {
			continue
		}
		for mark := range e.Marks {
			if group := c.marks[mark]; group != "" && !r.devices[group] && (r.gone || !slices.Contains(c.within[group], e.ID)) {
				for id, p := range c.places {
					if p.device == group {
						hide(id, true, e.Access)
						break
					}
				}
			}
		}
		for id, registry := range e.Entities {
			p, ok := c.places[id]
			if same := c.entry[registry]; e.Kind == KindArea && r.gone && same != "" {
				hide(same, false, e.Access)
			}
			if ok && !r.covers(id, p) && (p.registry != registry || e.Kind == KindDevice) {
				hide(id, true, e.Access)
			}
		}
	}
	return out
}

func (e *Exception) learn(now Exception) {
	if len(now.Marks)+len(now.Entities) > 0 {
		if e.Marks == nil {
			e.Marks = map[string]string{}
		}
		if e.Entities == nil {
			e.Entities = map[string]string{}
		}
		maps.Copy(e.Marks, now.Marks)
		maps.Copy(e.Entities, now.Entities)
	}
	e.Name, e.Registry = cmp.Or(now.Name, e.Name), cmp.Or(now.Registry, e.Registry)
}

// fresh describes what an exception covers now, without any memory.
func (c census) fresh(e Exception) Exception {
	r := c.reach(e)
	now := Exception{Kind: e.Kind, ID: e.ID, Access: e.Access, Marks: map[string]string{}, Entities: map[string]string{}, Since: c.newest, Unsure: e.Unsure}
	if a, ok := c.area(e.ID); ok && e.Kind == KindArea {
		now.Name, now.Registry = short(a.Name), a.created()
	}
	for _, d := range c.devices {
		if group := c.hardware[d.ID]; r.devices[group] || e.Kind == KindArea && slices.Contains(c.within[group], e.ID) {
			if e.Kind == KindDevice {
				now.Name = cmp.Or(now.Name, short(d.label()))
			}
			for _, mark := range d.marks() {
				if c.marks[mark] == group {
					now.Marks[mark] = d.ID
				}
			}
		}
	}
	for id, p := range c.places {
		if r.devices[p.device] || e.Kind == KindArea && slices.Contains(p.areas, e.ID) || e.Kind == KindEntity && r.entities[id] {
			now.Entities[id] = p.registry
			if e.Kind == KindEntity && (now.Registry == "" || p.registry == e.Registry) {
				now.Registry = p.registry
			}
		}
	}
	return now
}

// resolve decides about every current entity. The narrowest exception wins.
func (c census) resolve(entities []string, except []Exception) *scope {
	s := &scope{visible: map[string]bool{}, control: map[string]bool{}, known: map[string]bool{}, labels: c.labels(), except: except}
	var limits []reach
	for _, e := range except {
		r := c.reach(e)
		limits = append(limits, r)
		s.review = s.review || e.Unsure || r.Kind == KindArea && r.gone
	}
	// Whatever does not fit is technical if possible.
	slices.SortFunc(entities, func(a, b string) int {
		return cmp.Or(cmp.Compare(s.labels[a].rank(), s.labels[b].rank()), strings.Compare(a, b))
	})
	for _, id := range entities {
		s.known[id] = true
		if !ValidDevice(id) || len(s.visible) == EntityLimit {
			continue
		}
		see, act, p := true, true, c.of(id)
		for _, l := range limits {
			certain := l.covers(id, p)
			if certain || l.maybe(p) {
				see, act = see && l.Access == AccessRead, false
				s.review = s.review || !certain
			}
		}
		if see {
			s.visible[id] = true
			s.devices = append(s.devices, id)
		}
		if act {
			s.control[id] = true
		}
	}
	if len(entities) > EntityLimit {
		slog.Warn("Home Assistant has more entities than can be shared", "limit", EntityLimit)
	}
	return s
}

// access is what the scope allows for one entity.
func (s *scope) access(id string) string {
	switch {
	case s.control[id]:
		return "control"
	case s.visible[id]:
		return AccessRead
	}
	return AccessNone
}

// labels names every registered entity for the owner and Pip.
func (c census) labels() map[string]label {
	out := make(map[string]label, len(c.entities))
	for _, e := range c.entities {
		a, _ := c.area(c.places[e.ID].area)
		out[e.ID] = label{name: cmp.Or(e.Name, e.Original), area: a.Name, category: e.Category, diagnostic: e.Category == "diagnostic", hidden: e.Hidden != ""}
	}
	return out
}

// technical entities are details of a device that rarely matter alone.
func (l label) technical() bool { return l.category != "" || l.hidden }

func (l label) rank() int {
	if l.technical() {
		return 1
	}
	return 0
}

// A Limit is an exception as it applies now, for the owner's settings.
type Limit struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Access string `json:"access"`
	Name   string `json:"name,omitempty"`
	// Gone means that Home Assistant no longer has it. It still counts, since
	// it can come back or be replaced.
	Gone bool `json:"gone,omitzero"`
	// Unsure means that it is only left out because it may belong to something
	// that is. The owner decides by saving with or without it.
	Unsure bool `json:"unsure,omitzero"`
}

// limits lists the exceptions under the current IDs, with everything that is
// hidden until the owner decides. except has to follow the census.
func (c census) limits(entities []string, except []Exception) []Limit {
	out := []Limit{}
	add := func(l Limit) {
		if i := slices.IndexFunc(out, func(x Limit) bool { return x.Kind == l.Kind && x.ID == l.ID && x.Gone == l.Gone }); i < 0 {
			out = append(out, l)
		} else if l.Access == AccessNone {
			out[i].Access = AccessNone
		}
	}
	for _, e := range except {
		r := c.reach(e)
		l := Limit{e.Kind, e.ID, e.Access, e.Name, r.gone, e.Unsure}
		now := r.devices
		if e.Kind == KindEntity {
			now = maps.Clone(r.entities)
			maps.DeleteFunc(now, func(id string, _ bool) bool { _, ok := c.places[id]; return !ok })
		}
		if len(now) == 0 {
			add(l)
		}
		for l.ID = range now {
			add(l)
		}
	}
	for _, e := range except {
		r := c.reach(e)
		for _, id := range entities {
			p, ok := c.places[id]
			if !ok || r.covers(id, p) || !r.maybe(p) || slices.ContainsFunc(except, func(x Exception) bool { return x.Access == AccessNone && c.reach(x).covers(id, p) }) {
				continue
			}
			if p.device != "" && p.arrived > r.Since {
				add(Limit{Kind: KindDevice, ID: p.device, Access: e.Access, Unsure: true})
			} else {
				add(Limit{Kind: KindEntity, ID: id, Access: e.Access, Unsure: true})
			}
		}
	}
	slices.SortFunc(out, func(a, b Limit) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID), strings.Compare(a.Name, b.Name))
	})
	return out
}

// remember turns the owner's decision into exceptions. They saw the home as it
// was at seen, so anything newer is still open. What was remembered about
// things that are gone stays, and what is there now was decided one by one.
func (c census) remember(limits []Limit, before []Exception, seen float64) []Exception {
	before = c.follow(before)
	out := make([]Exception, 0, len(limits))
	for _, l := range limits {
		e := c.fresh(Exception{Kind: l.Kind, ID: l.ID, Access: l.Access})
		e.Since = min(seen, c.newest)
		for _, old := range before {
			r := c.reach(old)
			same := old.Kind == l.Kind && (old.ID == l.ID || l.Kind == KindDevice && r.devices[c.hardware[l.ID]] || l.Kind == KindEntity && r.entities[l.ID])
			if !same || l.Kind == KindArea && r.gone != l.Gone {
				continue
			}
			if l.Gone {
				e.Name, e.Registry = old.Name, old.Registry
				if l.Kind == KindArea {
					e.Marks, e.Entities = map[string]string{}, map[string]string{}
				}
			}
			// What arrived after the owner looked is not decided yet.
			unseen := func(p place) bool { return p.created > seen }
			for mark, device := range old.Marks {
				group := c.marks[mark]
				if group == "" || slices.ContainsFunc(c.entities, func(x registryEntry) bool { p := c.places[x.ID]; return p.device == group && unseen(p) }) {
					e.Marks[mark] = device
				}
			}
			for id, registry := range old.Entities {
				if p, taken := c.places[id]; !taken && c.entry[registry] == "" || taken && unseen(p) {
					e.Entities[id] = registry
				}
			}
		}
		out = append(out, e)
	}
	return out
}
