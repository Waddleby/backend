package home

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
)

type registryEntry struct {
	ID       string  `json:"entity_id"`
	Name     string  `json:"name"`
	Original string  `json:"original_name"`
	Area     string  `json:"area_id"`
	Device   string  `json:"device_id"`
	Platform string  `json:"platform"`
	Unique   string  `json:"unique_id"`
	Registry string  `json:"id"`
	Category string  `json:"entity_category"`
	Hidden   string  `json:"hidden_by"`
	Created  float64 `json:"created_at"`
}
type registryArea struct {
	ID      string         `json:"area_id"`
	Name    string         `json:"name"`
	Created jsontext.Value `json:"created_at"`
}
type registryDevice struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	UserName    string  `json:"name_by_user"`
	Area        string  `json:"area_id"`
	Parent      string  `json:"parent_device_id"`
	Connections [][]any `json:"connections"`
	Identifiers [][]any `json:"identifiers"`
	Created     float64 `json:"created_at"`
}

// created tells an area from a later one with the same ID.
func (a registryArea) created() string { return string(a.Created) }

// main reports the entity that stands for its whole device. Home Assistant
// refuses an area of its own for it.
func (e registryEntry) main() bool { return e.Device != "" && e.Name == "" && e.Original == "" }

func (e registryEntry) label() string { return cmp.Or(e.Name, e.Original, e.ID) }
func (d registryDevice) label() string {
	return cmp.Or(d.UserName, d.Name, "Device "+d.ID)
}

func (s *session) entries(ctx context.Context) (list []registryEntry, err error) {
	err = s.call(ctx, "config/entity_registry/list", nil, &list)
	return list, err
}

// rooms is how the home is arranged right now.
type rooms struct {
	areas    []registryArea
	devices  []registryDevice
	entities []registryEntry
}

func (s *session) rooms(ctx context.Context) (r rooms, err error) {
	if err = s.call(ctx, "config/area_registry/list", nil, &r.areas); err != nil {
		return r, err
	}
	if err = s.call(ctx, "config/device_registry/list", nil, &r.devices); err != nil {
		return r, err
	}
	r.entities, err = s.entries(ctx)
	return r, err
}

func (r rooms) area(id string) (registryArea, bool) {
	i := slices.IndexFunc(r.areas, func(a registryArea) bool { return a.ID == id })
	if id == "" || i < 0 {
		return registryArea{}, false
	}
	return r.areas[i], true
}
func (r rooms) device(id string) (registryDevice, bool) {
	i := slices.IndexFunc(r.devices, func(d registryDevice) bool { return d.ID == id })
	if id == "" || i < 0 {
		return registryDevice{}, false
	}
	return r.devices[i], true
}
func (r rooms) entity(id string) (registryEntry, bool) {
	i := slices.IndexFunc(r.entities, func(e registryEntry) bool { return e.ID == id })
	if i < 0 {
		return registryEntry{}, false
	}
	return r.entities[i], true
}

// located returns the area a device is in. Part of a larger device without an
// area of its own is where that device is.
func (r rooms) located(d registryDevice) string {
	if parent, ok := r.device(d.Parent); ok && d.Area == "" {
		return parent.Area
	}
	return d.Area
}

// taken compares names like Home Assistant, without case and spaces.
func (r rooms) taken(name, except string) bool {
	normal := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
	return slices.ContainsFunc(r.areas, func(a registryArea) bool { return a.ID != except && normal(a.Name) == normal(name) })
}

// shared returns the devices with at least one shared entity.
func (c *Client) sharedDevices(r rooms) map[string][]string {
	out := map[string][]string{}
	for _, e := range r.entities {
		if e.Device != "" && c.sees(e.ID) {
			out[e.Device] = append(out[e.Device], e.ID)
		}
	}
	return out
}

func (c *Client) listAreas(ctx context.Context, s *session, in arguments, _ *time.Location) (any, error) {
	r, err := s.rooms(ctx)
	if err != nil {
		return nil, err
	}
	type area struct {
		ID   string `json:"area"`
		Name string `json:"name"`
	}
	type device struct {
		ID       string   `json:"device"`
		Name     string   `json:"name"`
		Area     string   `json:"area,omitempty"`
		Entities []string `json:"entities"`
	}
	type entity struct {
		ID   string `json:"entity"`
		Name string `json:"name,omitempty"`
		Area string `json:"area,omitempty"`
	}
	out := struct {
		Areas    []area   `json:"areas"`
		Devices  []device `json:"devices"`
		Entities []entity `json:"entities"`
		Omitted  int      `json:"omitted,omitzero"`
		Note     string   `json:"note"`
	}{[]area{}, []device{}, []entity{}, 0, "All areas are listed, but only devices and entities the owner shares. An entity follows its device unless it has its own area."}
	search := in["search"]
	for _, a := range r.areas {
		out.Areas = append(out.Areas, area{a.ID, clip(a.Name, 100)})
	}
	shared := c.sharedDevices(r)
	for _, d := range r.devices {
		if ids := shared[d.ID]; ids != nil {
			slices.Sort(ids)
			a, _ := r.area(r.located(d))
			if matches(search, append([]string{d.ID, d.label(), a.ID, a.Name}, ids...)...) {
				out.Devices = append(out.Devices, device{d.ID, clip(d.label(), 100), a.ID, ids})
			}
		}
	}
	for _, e := range r.entities {
		if c.sees(e.ID) && (e.Device == "" || e.Area != "") {
			a, _ := r.area(e.Area)
			if matches(search, e.ID, e.label(), a.ID, a.Name) {
				out.Entities = append(out.Entities, entity{e.ID, clip(e.label(), 100), e.Area})
			}
		}
	}
	var omitted int
	out.Areas, out.Omitted = fit(out.Areas, answerLimit/3)
	out.Devices, omitted = fit(out.Devices, answerLimit/3)
	out.Omitted += omitted
	out.Entities, omitted = fit(out.Entities, answerLimit/3)
	out.Omitted += omitted
	return out, nil
}

func validName(s string) bool { return strings.TrimSpace(s) == s && agenttools.Text(s, 100) }

// parts returns what belongs to a larger device and has no area of its own. It
// follows that device when it moves and carries its name.
func (r rooms) parts(d registryDevice) (list []registryDevice) {
	for _, part := range r.devices {
		if part.Parent == d.ID && part.Area == "" {
			list = append(list, part)
		}
	}
	return list
}

// inside lists the entities of one device, or only those that follow its area.
func (c *Client) inside(r rooms, device string, following bool) (list []touched) {
	for _, e := range r.entities {
		if e.Device == device && (!following || e.Area == "") {
			list = append(list, touched{e.ID, c.sees(e.ID)})
		}
	}
	return list
}

// describeDevice shows a device with its parts and returns all of it for the
// comparison before the change runs.
func (c *Client) describeDevice(p *plan, r rooms, d registryDevice, following bool, partsLabel string) string {
	shared := c.sharedDevices(r)
	entities := c.inside(r, d.ID, following)
	var parts []touched
	state := []string{d.ID, d.Name, d.UserName, d.Area, r.areaName(r.located(d))}
	for _, part := range r.parts(d) {
		parts = append(parts, touched{part.label(), shared[part.ID] != nil})
		state = append(state, part.ID, part.label())
		entities = append(entities, c.inside(r, part.ID, following)...)
	}
	p.add("Entities", listed(entities))
	p.add(partsLabel, listed(parts))
	for _, e := range entities {
		state = append(state, fmt.Sprint(e))
	}
	return hash(state...)
}

// effect says what a change of the areas gives to Pip or takes away, since an
// area can be left out.
func (c *Client) effect(p *plan, now, after rooms) {
	s := c.scope()
	if len(s.except) == 0 {
		return
	}
	entities := slices.Collect(maps.Keys(s.known))
	next := after.census()
	before, then := now.census().resolve(entities, s.except), next.resolve(entities, next.follow(s.except))
	var gains, loses []touched
	for _, id := range entities {
		switch a, b := before.access(id), then.access(id); {
		case a == b:
		case b == "control" || a == AccessNone:
			gains = append(gains, touched{id + ": " + access[b], true})
		default:
			loses = append(loses, touched{id + ": " + access[b], true})
		}
	}
	p.add("Pip gets more access", listed(gains))
	p.add("Pip loses access", listed(loses))
	p.State = hash(p.State, listed(gains), listed(loses))
}

var access = map[string]string{AccessNone: "not shared", AccessRead: "view", "control": "view and control"}

// planArea covers the changes to areas and devices. Only an owner's approval
// ever shows the name of a device that is not shared.
func (c *Client) planArea(ctx context.Context, s *session, tool string, in arguments) (plan, error) {
	if !s.admin {
		return plan{}, ErrAdmin
	}
	r, err := s.rooms(ctx)
	if err != nil {
		return plan{}, err
	}
	area, known := r.area(in["area"])
	name := in["name"]
	reread := func(check func(rooms) (string, bool)) func(context.Context, *session) (string, bool, error) {
		return func(ctx context.Context, s *session) (string, bool, error) {
			now, err := s.rooms(ctx)
			if err != nil {
				return "", false, err
			}
			observed, ok := check(now)
			return observed, ok, nil
		}
	}
	switch tool {
	case agenttools.HomeCreateArea:
		if !validName(name) || r.taken(name, "") {
			return plan{}, ErrRequest
		}
		p := plan{Title: "Create area", Effect: "Home Assistant adds an empty area.", State: hash("absent", name), Subject: name}
		p.add("Area", name)
		p.run = write("config/area_registry/create", map[string]any{"name": name}, reread(func(now rooms) (string, bool) {
			return name, slices.ContainsFunc(now.areas, func(a registryArea) bool { return a.Name == name })
		}))
		return p, nil
	case agenttools.HomeRenameArea:
		if !known || !validName(name) || name == area.Name || r.taken(name, area.ID) {
			return plan{}, ErrRequest
		}
		p := plan{Title: "Rename area", Effect: "Home Assistant changes the name. Its ID stays, so automations that use the ID keep working. Voice commands and templates need the new name.", State: hash(area.ID, area.Name), Subject: area.Name}
		p.add("Area", area.Name)
		p.add("New name", name)
		p.add("ID", area.ID)
		p.run = write("config/area_registry/update", map[string]any{"area_id": area.ID, "name": name}, reread(func(now rooms) (string, bool) {
			a, _ := now.area(area.ID)
			return a.Name, a.Name == name
		}))
		return p, nil
	case agenttools.HomeDeleteArea:
		if !known {
			return plan{}, ErrRequest
		}
		return c.planDeletion(ctx, s, r, area)
	case agenttools.HomeRenameDevice:
		d, ok := r.device(in["device"])
		if !ok || c.sharedDevices(r)[d.ID] == nil {
			return plan{}, ErrDevice
		}
		if !validName(name) || name == d.label() {
			return plan{}, ErrRequest
		}
		p := plan{Title: "Rename device", Effect: "Home Assistant changes the name of the whole device. The names of its entities can change with it. Entity IDs stay.", Subject: d.label()}
		p.add("Device", d.label())
		p.add("New name", name)
		p.add("Area", r.areaName(r.located(d)))
		p.add("ID", d.ID)
		p.State = c.describeDevice(&p, r, d, false, "Parts that carry its name")
		p.run = write("config/device_registry/update", map[string]any{"device_id": d.ID, "name_by_user": name}, reread(func(now rooms) (string, bool) {
			d, _ := now.device(d.ID)
			return d.label(), d.UserName == name
		}))
		return p, nil
	case agenttools.HomeAssignArea:
		if in["area"] != "" && !known {
			return plan{}, ErrRequest
		}
		return c.planAssignment(r, area, in["target"], reread)
	}
	return plan{}, ErrRequest
}

const noArea = "No area"

func (r rooms) areaName(id string) string {
	a, _ := r.area(id)
	return cmp.Or(a.Name, noArea)
}

func (c *Client) planAssignment(r rooms, area registryArea, target string, reread func(func(rooms) (string, bool)) func(context.Context, *session) (string, bool, error)) (plan, error) {
	p := plan{Title: "Move to area"}
	if area.ID == "" {
		p.Title = "Remove from area"
	}
	// JSON null clears the area. An empty string would be an unknown one.
	var value any
	if area.ID != "" {
		value = area.ID
	}
	if ValidDevice(target) {
		e, ok := r.entity(target)
		if !c.sees(target) || !ok {
			return plan{}, ErrDevice
		}
		if e.main() {
			return plan{}, agenttools.ErrHomeMain
		}
		if e.Area == area.ID {
			return plan{}, ErrRequest
		}
		p.Subject = e.label()
		p.Effect = "Home Assistant changes the area of this one entity. Automations and voice commands for an area include what is in it."
		p.add("Device", e.label())
		p.add("ID", e.ID)
		before, after := r.areaName(e.Area), r.areaName(area.ID)
		if d, ok := r.device(e.Device); ok {
			follows := " (follows its device, " + r.areaName(r.located(d)) + ")"
			if e.Area == "" {
				before += follows
			}
			if area.ID == "" {
				after += follows
			}
		}
		p.add("Area now", before)
		p.add("New area", after)
		p.State = hash(e.ID, e.label(), e.Area, before, area.ID, area.Name)
		moved := r
		moved.entities = slices.Clone(r.entities)
		moved.entities[slices.IndexFunc(moved.entities, func(x registryEntry) bool { return x.ID == e.ID })].Area = area.ID
		c.effect(&p, r, moved)
		p.run = write("config/entity_registry/update", map[string]any{"entity_id": e.ID, "area_id": value}, reread(func(now rooms) (string, bool) {
			e, ok := now.entity(e.ID)
			return now.areaName(e.Area), ok && e.Area == area.ID
		}))
		return p, nil
	}
	d, ok := r.device(target)
	if !ok || c.sharedDevices(r)[d.ID] == nil {
		return plan{}, ErrDevice
	}
	if d.Area == area.ID {
		return plan{}, ErrRequest
	}
	p.Subject = d.label()
	p.Effect = "Home Assistant moves the whole device. Its entities and parts follow unless they have their own area. Automations and voice commands for an area include what is in it."
	p.add("Device", d.label())
	p.add("Area now", r.areaName(r.located(d)))
	after := d
	after.Area = area.ID
	p.add("New area", r.areaName(r.located(after)))
	p.add("ID", d.ID)
	p.State = hash(c.describeDevice(&p, r, d, true, "Parts that move with it"), area.ID, area.Name)
	moved := r
	moved.devices = slices.Clone(r.devices)
	moved.devices[slices.IndexFunc(moved.devices, func(x registryDevice) bool { return x.ID == d.ID })].Area = area.ID
	c.effect(&p, r, moved)
	p.run = write("config/device_registry/update", map[string]any{"device_id": d.ID, "area_id": value}, reread(func(now rooms) (string, bool) {
		d, ok := now.device(d.ID)
		return now.areaName(d.Area), ok && d.Area == area.ID
	}))
	return p, nil
}

func (c *Client) planDeletion(ctx context.Context, s *session, r rooms, area registryArea) (plan, error) {
	var devices, entities, uses []touched
	shared := c.sharedDevices(r)
	for _, d := range r.devices {
		if r.located(d) == area.ID {
			devices = append(devices, touched{d.label(), shared[d.ID] != nil})
		}
	}
	for _, e := range r.entities {
		if e.Area == area.ID {
			entities = append(entities, touched{e.ID, c.sees(e.ID)})
		}
	}
	// An owner who deletes an area needs to know what stops working.
	var related map[string][]string
	if err := s.call(ctx, "search/related", map[string]any{"item_type": "area", "item_id": area.ID}, &related); err != nil {
		return plan{}, err
	}
	for _, id := range slices.Concat(related["automation"], related["script"], related["scene"]) {
		uses = append(uses, touched{id, c.sees(id)})
	}
	none := func(list []touched) string { return cmp.Or(listed(list), "None") }
	p := plan{Title: "Delete area", Destructive: true, Subject: area.Name,
		Effect: "Home Assistant deletes this area for good. Its devices and entities stay but lose their area. Automations, scripts and voice commands that target the area stop working."}
	p.add("Area", area.Name)
	p.add("ID", area.ID)
	p.add("Devices that lose their area", none(devices))
	p.add("Entities that lose their own area", none(entities))
	p.add("Automations, scripts and scenes connected to it", none(uses))
	p.State = hash(area.ID, area.Name, fmt.Sprint(devices), fmt.Sprint(entities), fmt.Sprint(uses))
	left := rooms{areas: slices.DeleteFunc(slices.Clone(r.areas), func(a registryArea) bool { return a.ID == area.ID }), devices: slices.Clone(r.devices), entities: slices.Clone(r.entities)}
	for i := range left.devices {
		if left.devices[i].Area == area.ID {
			left.devices[i].Area = ""
		}
	}
	for i := range left.entities {
		if left.entities[i].Area == area.ID {
			left.entities[i].Area = ""
		}
	}
	c.effect(&p, r, left)
	p.run = write("config/area_registry/delete", map[string]any{"area_id": area.ID}, func(ctx context.Context, s *session) (string, bool, error) {
		now, err := s.rooms(ctx)
		_, exists := now.area(area.ID)
		return "deleted", !exists, err
	})
	return p, nil
}
