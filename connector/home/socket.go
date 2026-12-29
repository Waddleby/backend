package home

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"waddleby.local/waddleby/connector"
)

type frame struct {
	ID      int            `json:"id"`
	Type    string         `json:"type"`
	Success *bool          `json:"success"`
	Event   jsontext.Value `json:"event"`
	Result  jsontext.Value `json:"result"`
	Error   struct {
		Code string `json:"code"`
	} `json:"error"`
}

// A session is one authenticated connection. Provider messages and frames
// stay out of errors and logs, since they can contain device names.
type session struct {
	conn         *websocket.Conn
	user         string
	admin        bool
	id           int
	subscription int
	// registries are the subscriptions to changes of Home Assistant's registry.
	registries []int
	early      []delta
	// frames carries what pump reads, so that a session can also wait for
	// something else.
	frames chan frame
}

func (c *Client) dial(ctx context.Context) (*session, error) {
	if c.refused.Load() {
		return nil, ErrSignIn
	}
	conn, _, err := websocket.Dial(ctx, c.endpoint, &websocket.DialOptions{HTTPClient: c.http})
	if err != nil {
		return nil, ErrUnavailable
	}
	conn.SetReadLimit(32 << 20) // a snapshot or a day of history
	s := &session{conn: conn}
	fail := func(err error) (*session, error) { s.close(); return nil, err }
	f, err := s.read(ctx)
	if err != nil || f.Type != "auth_required" || s.send(ctx, map[string]any{"type": "auth", "access_token": c.cfg.Token}) != nil {
		return fail(ErrUnavailable)
	}
	f, err = s.read(ctx)
	if err != nil {
		return fail(err)
	}
	if f.Type == "auth_invalid" {
		c.refused.Store(true)
		return fail(ErrSignIn)
	}
	if f.Type != "auth_ok" {
		return fail(ErrUnavailable)
	}
	var user struct {
		ID    string `json:"id"`
		Admin bool   `json:"is_admin"`
	}
	if err := s.call(ctx, "auth/current_user", nil, &user); err != nil {
		return fail(err)
	}
	s.user, s.admin = c.origin+" / "+user.ID, user.Admin
	if user.ID == "" || !(connector.Account{ID: ID, User: s.user}).Valid() {
		return fail(ErrUnavailable)
	}
	return s, nil
}

func (s *session) close() { _ = s.conn.CloseNow() }

// pump reads the connection from now on. Requests then have to come from the
// one goroutine that reads the answers.
func (s *session) pump(ctx context.Context) error {
	for {
		f, err := s.receive(ctx)
		if err != nil {
			return err
		}
		select {
		case s.frames <- f:
		case <-ctx.Done():
			return nil
		}
	}
}

// await returns the next update, or due once the channel fires.
func (s *session) await(ctx context.Context, timer <-chan time.Time) (d delta, due bool, err error) {
	for len(s.early) == 0 {
		select {
		case <-ctx.Done():
			return d, false, ErrUnavailable
		case <-timer:
			return d, true, nil
		case f := <-s.frames:
			if d, ok, err := s.event(f); ok || err != nil {
				return d, false, err
			}
		}
	}
	d, err = s.next(ctx)
	return d, false, err
}

func (s *session) read(ctx context.Context) (frame, error) {
	if s.frames == nil {
		return s.receive(ctx)
	}
	select {
	case f := <-s.frames:
		return f, nil
	case <-ctx.Done():
		return frame{}, ErrUnavailable
	}
}

func (s *session) receive(ctx context.Context) (frame, error) {
	kind, data, err := s.conn.Read(ctx)
	var f frame
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &f) != nil {
		return f, ErrUnavailable
	}
	return f, nil
}

func (s *session) send(ctx context.Context, msg map[string]any) error {
	b, err := json.Marshal(msg)
	if err == nil {
		err = s.conn.Write(ctx, websocket.MessageText, b)
	}
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *session) request(ctx context.Context, kind string, fields map[string]any) (int, error) {
	s.id++
	msg := map[string]any{"id": s.id, "type": kind}
	maps.Copy(msg, fields)
	return s.id, s.send(ctx, msg)
}

// Call sends one request and waits for its answer. Live changes that arrive
// in between are kept in order for next.
func (s *session) call(ctx context.Context, kind string, fields map[string]any, out any) error {
	id, err := s.request(ctx, kind, fields)
	if err != nil {
		return err
	}
	for {
		f, err := s.read(ctx)
		if err != nil {
			return err
		}
		if d, ok, err := s.event(f); err != nil {
			return err
		} else if ok {
			s.early = append(s.early, d)
			continue
		}
		if f.ID != id || f.Type != "result" || f.Success == nil {
			return ErrUnavailable
		}
		if !*f.Success {
			if f.Error.Code == "unauthorized" {
				return ErrDevice
			}
			return ErrRejected
		}
		if out != nil && json.Unmarshal(f.Result, out) != nil {
			return ErrUnavailable
		}
		return nil
	}
}

func (s *session) next(ctx context.Context) (delta, error) {
	if len(s.early) > 0 {
		d := s.early[0]
		s.early = s.early[1:]
		return d, nil
	}
	for {
		f, err := s.read(ctx)
		if err != nil {
			return delta{}, err
		}
		if d, ok, err := s.event(f); ok || err != nil {
			return d, err
		}
	}
}

// event reads an update of one of the session's subscriptions.
func (s *session) event(f frame) (d delta, ok bool, err error) {
	switch {
	case f.Type != "event":
		return d, false, nil
	case slices.Contains(s.registries, f.ID):
		d.moved = new(movement)
		err = json.Unmarshal(f.Event, d.moved)
	case s.subscription != 0 && f.ID == s.subscription:
		err = json.Unmarshal(f.Event, &d)
	default:
		return d, false, nil
	}
	if err != nil {
		return d, false, ErrUnavailable
	}
	return d, true, nil
}

// Subscribe asks only for the given devices. A device that no longer exists
// is simply missing from the snapshot.
func (s *session) subscribe(ctx context.Context, devices []string) (states, error) {
	if len(devices) == 0 {
		return nil, ErrDevice
	}
	allowed := make(map[string]bool, len(devices))
	for _, id := range devices {
		allowed[id] = true
	}
	s.subscription = s.id + 1
	if err := s.call(ctx, "subscribe_entities", map[string]any{"entity_ids": devices}, nil); err != nil {
		return nil, err
	}
	d, err := s.next(ctx)
	if err != nil {
		return nil, err
	}
	m := states{}
	m.apply(allowed, d, nil)
	return m, nil
}

func (s *session) keepAlive(ctx context.Context, alive func()) error {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			ping, cancel := context.WithTimeout(ctx, 8*time.Second)
			err := s.conn.Ping(ping)
			cancel()
			if err != nil {
				return ErrUnavailable
			}
			alive()
		}
	}
}

// Names, areas and diagnostic flags help the owner and Pip recognize a
// device. Index zero is a valid category and differs from none.
type label struct {
	name, area, category string
	diagnostic, hidden   bool
}

func (s *session) registry(ctx context.Context) (map[string]label, error) {
	var entities struct {
		Categories map[string]string `json:"entity_categories"`
		Entities   []struct {
			ID       string `json:"ei"`
			Name     string `json:"en"`
			Area     string `json:"ai"`
			Device   string `json:"di"`
			Category *int   `json:"ec"`
			Hidden   bool   `json:"hb"`
		} `json:"entities"`
	}
	out := map[string]label{}
	// Entities without a registry entry still work, just without a label.
	if err := s.call(ctx, "config/entity_registry/list_for_display", nil, &entities); err != nil {
		return out, optional(err)
	}
	var areas []struct {
		ID   string `json:"area_id"`
		Name string `json:"name"`
	}
	if err := optional(s.call(ctx, "config/area_registry/list", nil, &areas)); err != nil {
		return out, err
	}
	var devices []struct {
		ID   string `json:"id"`
		Area string `json:"area_id"`
	}
	if err := optional(s.call(ctx, "config/device_registry/list", nil, &devices)); err != nil {
		return out, err
	}
	rooms, home := map[string]string{}, map[string]string{}
	for _, a := range areas {
		rooms[a.ID] = a.Name
	}
	for _, d := range devices {
		home[d.ID] = d.Area
	}
	for _, e := range entities.Entities {
		area := e.Area
		if area == "" {
			area = home[e.Device]
		}
		l := label{name: e.Name, area: rooms[area], hidden: e.Hidden}
		if e.Category != nil {
			l.category = entities.Categories[strconv.Itoa(*e.Category)]
			l.diagnostic = l.category == "diagnostic"
		}
		out[e.ID] = l
	}
	return out, nil
}

// A restricted user may lack a registry. Only a lost connection is fatal.
func optional(err error) error {
	if err == ErrRejected || err == ErrDevice {
		return nil
	}
	return err
}

// Home Assistant marks every change with the request that caused it. Skip
// Pip's own changes. The event can arrive before the answer, so a caller holds
// the lock until it knows the marker.
type echoes struct {
	sync.Mutex
	until map[string]time.Time
}

func (e *echoes) own(id string) bool {
	if id == "" {
		return false
	}
	e.Lock()
	defer e.Unlock()
	return time.Now().Before(e.until[id])
}
