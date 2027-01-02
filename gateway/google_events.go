package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// Google announces changes in two ways. Gmail publishes to Pub/Sub. Calendar
// and Drive call an HTTPS address. Tasks and Contacts offer neither. Every
// announcement only brings an already permitted check forward, so a forged or
// repeated one can neither supply content nor widen access. The regular checks
// stay on, because Google may drop announcements.
const (
	googleWatches = "google-events"
	watchTTL      = 7*24*time.Hour - time.Hour
	watchMargin   = 12 * time.Hour
	// Google confirms a new address with a first call.
	watchConfirm = 2 * time.Minute
)

type changeQueue interface {
	SourceChanged(ctx context.Context, route, principal string) error
}

// googleWatch is one account's registration. It survives a restart, so a new
// process neither registers twice nor forgets which calls to accept.
type googleWatch struct {
	Binding  string    `json:"binding"`
	ID       string    `json:"id,omitempty"`
	Key      string    `json:"key,omitempty"`
	Token    string    `json:"token,omitempty"`
	Resource string    `json:"resource,omitempty"`
	Address  string    `json:"address,omitempty"`
	Created  time.Time `json:"created,omitzero"`
	Expires  time.Time `json:"expires,omitzero"`
	Retry    time.Time `json:"retry,omitzero"`
	Fails    int       `json:"fails,omitzero"`
	Live     bool      `json:"live,omitzero"`
}

func (w googleWatch) status() string {
	switch {
	case w.Live:
		return "live"
	case w.Fails > 0:
		return "unavailable"
	}
	return "pending"
}

// callbackBase is the address Google or Slack already use for sign-in.
func (c *Service) callbackBase() string {
	var known []string
	for _, app := range c.providers().google {
		known = append(known, app.RedirectURL)
	}
	for _, app := range c.providers().slack {
		known = append(known, app.client.RedirectURL)
	}
	for _, raw := range known {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "https" && u.Host != "" {
			return "https://" + u.Host
		}
	}
	return ""
}

// watchable uses the same consent as the automatic check it brings forward.
func (c *Service) watchable(t target, p policy) bool {
	switch t.Service {
	case "gmail":
		if c.eventsFor(t) == nil {
			return false
		}
	case "calendar", "drive":
		if c.callbackBase() == "" {
			return false
		}
	default:
		return false
	}
	if !p.Poll || !p.Automation || p.Rev == "" || t.Entry.GrantID == "" {
		return false
	}
	_, ok := permitted(t, p, turn.ToolQuery{Tool: turn.PollTool(t.Service)}, true)
	return ok
}

// Caller holds c.mu.
func (c *Service) loadWatches() error {
	if c.watches != nil {
		return nil
	}
	saved, err := settings.Read[map[string]googleWatch](c.policyDir(), googleWatches)
	if err != nil {
		return err
	}
	c.watches = map[string]googleWatch{}
	for id, w := range saved {
		// A restart usually follows a changed setup. Try again right away.
		w.Retry, w.Fails = time.Time{}, 0
		c.watches[id] = w
	}
	return nil
}

// updateWatch changes the registration only while it is still the expected one.
func (c *Service) updateWatch(id, expected string, change func(*googleWatch)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loadWatches() != nil {
		return false
	}
	w := c.watches[id]
	if w.ID != expected {
		return false
	}
	change(&w)
	c.watches[id] = w
	if err := settings.Save(c.policyDir(), googleWatches, c.watches); err != nil {
		slog.Warn("cannot save Google event registration")
	}
	return true
}

type watchedAccount struct {
	target target
	policy policy
	watch  googleWatch
}

// watchAccounts returns what should be registered and what should be stopped.
func (c *Service) watchAccounts() (active, retired []watchedAccount, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err = c.loadWatches(); err != nil {
		return nil, nil, err
	}
	targets, err := c.targets()
	if err != nil {
		return nil, nil, err
	}
	kept := map[string]googleWatch{}
	for _, t := range targets {
		p, err := c.policy(t)
		if err != nil {
			continue
		}
		w, known := c.watches[t.ID]
		if c.watchable(t, p) {
			if w.Binding != t.binding() {
				w = googleWatch{Binding: t.binding()}
			}
			kept[t.ID] = w
			active = append(active, watchedAccount{t, p, w})
		} else if known && w.ID != "" && w.Binding == t.binding() {
			retired = append(retired, watchedAccount{t, p, w})
		}
	}
	if maps.Equal(c.watches, kept) {
		return active, retired, nil
	}
	c.watches = kept
	return active, retired, settings.Save(c.policyDir(), googleWatches, kept)
}

func (c *Service) watchReader(ctx context.Context, t target, rev string) (googleReader, error) {
	token, err := c.accountToken(ctx, t)
	return googleReader{token: token, current: func() bool { return ctx.Err() == nil && (rev == "" || c.current(t, rev)) }}, err
}

// A stopped address may still be called until Google catches up. The callback
// rejects it either way.
func stopChannel(ctx context.Context, g googleReader, service string, w googleWatch) {
	if w.ID == "" || w.Resource == "" {
		return
	}
	base := calendarBase
	if service == "drive" {
		base = driveBase
	}
	_, _ = g.request(ctx, "POST", base+"channels/stop", nil, map[string]string{"id": w.ID, "resourceId": w.Resource})
}

func (c *Service) syncGoogleWatches(ctx context.Context) error {
	active, retired, err := c.watchAccounts()
	if err != nil {
		return err
	}
	for _, a := range retired {
		if g, err := c.watchReader(ctx, a.target, ""); err == nil && a.target.Service != "gmail" {
			stopChannel(ctx, g, a.target.Service, a.watch)
		}
	}
	for _, a := range active {
		if err := c.renewWatch(ctx, a, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("Google events unavailable, regular checks remain active", "service", a.target.Service, "reason", watchFailure(err))
		}
	}
	return ctx.Err()
}

var errUnconfirmed = errors.New("callback address not confirmed by Google")

func watchFailure(err error) string {
	if errors.Is(err, errUnconfirmed) {
		return "callback address not reachable from the internet"
	}
	return "registration refused; check the topic permission, API and sign-in"
}

func (c *Service) renewWatch(ctx context.Context, a watchedAccount, now time.Time) error {
	w, t := a.watch, a.target
	if now.Before(w.Retry) {
		return nil
	}
	fail := func(id string, cause error) error {
		c.updateWatch(t.ID, id, func(w *googleWatch) {
			if a.watch.Live && a.watch.Expires.After(now) {
				// A failed renewal leaves the current registration working.
				*w = a.watch
				w.Retry = now.Add(time.Hour)
				return
			}
			fails := min(w.Fails+1, 6)
			*w = googleWatch{Binding: w.Binding, Fails: fails, Retry: now.Add(min(24*time.Hour, time.Hour<<(fails-1)))}
		})
		return cause
	}
	if w.ID != "" && w.Expires.After(now.Add(watchMargin)) {
		if t.Service == "gmail" {
			// Google asks for a daily renewal.
			if now.Sub(w.Created) < 24*time.Hour {
				return nil
			}
		} else if w.Live || now.Sub(w.Created) < watchConfirm {
			return nil
		} else {
			if g, err := c.watchReader(ctx, t, a.policy.Rev); err == nil {
				stopChannel(ctx, g, t.Service, w)
			}
			return fail(w.ID, errUnconfirmed)
		}
	}
	g, err := c.watchReader(ctx, t, a.policy.Rev)
	if err != nil {
		return fail(w.ID, err)
	}
	next := googleWatch{Binding: t.binding(), ID: rand.Text(), Created: now, Fails: w.Fails}
	if t.Service == "gmail" {
		if next.Address, err = g.address(ctx, "gmail"); err != nil || next.Address == "" {
			return fail(w.ID, errors.Join(errDenied, err))
		}
		events := c.eventsFor(t)
		if events == nil {
			return fail(w.ID, errDenied)
		}
		next.Expires, err = watchInbox(ctx, g, events.topic, now)
		if err != nil {
			return fail(w.ID, err)
		}
		next.Live, next.Fails = true, 0
		c.updateWatch(t.ID, w.ID, func(w *googleWatch) { *w = next })
		return nil
	}
	// Save first. Google can confirm the address before it answers this call.
	next.Key, next.Token = rand.Text(), rand.Text()
	if !c.updateWatch(t.ID, w.ID, func(w *googleWatch) { *w = next }) {
		return nil
	}
	resource, expires, err := openChannel(ctx, g, t.Service, c.callbackBase()+"/v1/hooks/"+url.PathEscape(t.ID)+"/"+next.Key, next, now)
	if err != nil {
		return fail(next.ID, err)
	}
	c.updateWatch(t.ID, next.ID, func(w *googleWatch) { w.Resource, w.Expires = resource, expires })
	stopChannel(ctx, g, t.Service, w)
	return nil
}

// A new registration replaces the mailbox's previous one.
func watchInbox(ctx context.Context, g googleReader, topic string, now time.Time) (time.Time, error) {
	data, err := g.request(ctx, "POST", mailBase+"watch", nil, map[string]any{"topicName": topic, "labelIds": []string{"INBOX"}, "labelFilterBehavior": "INCLUDE"})
	if err != nil {
		return time.Time{}, err
	}
	return watchExpiry(data, now)
}

func openChannel(ctx context.Context, g googleReader, service, address string, w googleWatch, now time.Time) (string, time.Time, error) {
	endpoint := calendarBase + "calendars/primary/events/watch"
	var params url.Values
	if service == "drive" {
		var start struct {
			Token string `json:"startPageToken"`
		}
		if err := g.read(ctx, driveBase+"changes/startPageToken", url.Values{"supportsAllDrives": {"true"}}, &start); err != nil {
			return "", time.Time{}, err
		}
		if start.Token == "" {
			return "", time.Time{}, errDenied
		}
		endpoint = driveBase + "changes/watch"
		params = url.Values{"pageToken": {start.Token}, "supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"}}
	}
	data, err := g.request(ctx, "POST", endpoint, params, map[string]any{"id": w.ID, "type": "web_hook", "address": address, "token": w.Token, "expiration": now.Add(watchTTL).UnixMilli()})
	if err != nil {
		return "", time.Time{}, err
	}
	var out struct {
		ID       string `json:"id"`
		Resource string `json:"resourceId"`
	}
	if json.Unmarshal(data, &out) != nil || out.ID != w.ID || out.Resource == "" || len(out.Resource) > 256 {
		return "", time.Time{}, errDenied
	}
	expires, err := watchExpiry(data, now)
	return out.Resource, expires, err
}

// The expiry is in milliseconds. Google documents a number and sends a string.
func watchExpiry(data []byte, now time.Time) (time.Time, error) {
	var out struct {
		Expires jsontext.Value `json:"expiration"`
	}
	if json.Unmarshal(data, &out) != nil {
		return time.Time{}, errDenied
	}
	ms, err := strconv.ParseInt(strings.Trim(string(out.Expires), `"`), 10, 64)
	if at := time.UnixMilli(ms); err == nil && at.After(now) && at.Before(now.Add(31*24*time.Hour)) {
		return at, nil
	}
	return time.Time{}, errDenied
}

// googleHook accepts a Calendar or Drive call. The path, channel and token are
// random per registration. There is no body to trust.
func (c *Service) googleHook(w http.ResponseWriter, r *http.Request, id, key string) {
	c.grants.RLock()
	defer c.grants.RUnlock()
	c.mu.Lock()
	t, p, err := c.lookup(id)
	loaded := c.loadWatches()
	watch := c.watches[id]
	c.mu.Unlock()
	same := func(a, b string) bool { return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
	resource := r.Header.Get("X-Goog-Resource-Id")
	if err != nil || loaded != nil || !c.watchable(t, p) || watch.Binding != t.binding() || !same(key, watch.Key) || !same(r.Header.Get("X-Goog-Channel-Id"), watch.ID) ||
		!same(r.Header.Get("X-Goog-Channel-Token"), watch.Token) || watch.Resource != "" && !same(resource, watch.Resource) {
		w.WriteHeader(404)
		return
	}
	if !watch.Live {
		c.updateWatch(id, watch.ID, func(w *googleWatch) { w.Live, w.Fails = true, 0 })
	}
	if r.Header.Get("X-Goog-Resource-State") != "sync" {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		queue, ok := c.Store.(changeQueue)
		if !ok || queue.SourceChanged(ctx, id, "mcp:"+t.Entry.GrantID) != nil {
			w.WriteHeader(503)
			return
		}
	}
	w.WriteHeader(200)
}

// receiveMail matches a Gmail announcement to the mailboxes it names.
func (c *Service) receiveMail(ctx context.Context, item meetMessage) error {
	var data struct {
		Address string `json:"emailAddress"`
	}
	if len(item.Message.Data) > 1024 || json.Unmarshal(item.Message.Data, &data) != nil || data.Address == "" {
		return nil
	}
	queue, ok := c.Store.(changeQueue)
	if !ok {
		return nil
	}
	type mailbox struct{ route, principal string }
	var found []mailbox
	c.mu.Lock()
	for id, w := range c.watches {
		if !w.Live || !strings.EqualFold(w.Address, data.Address) {
			continue
		}
		if t, p, err := c.lookup(id); err == nil && t.Service == "gmail" && t.binding() == w.Binding && c.watchable(t, p) {
			found = append(found, mailbox{id, "mcp:" + t.Entry.GrantID})
		}
	}
	c.mu.Unlock()
	for _, m := range found {
		if err := queue.SourceChanged(ctx, m.route, m.principal); err != nil {
			return err
		}
	}
	return nil
}

// mailWatched reports whether Gmail sends events for an account of this app.
func (c *Service) mailWatched(app GoogleApp) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, w := range c.watches {
		if !w.Live || !strings.HasSuffix(id, ".gmail") {
			continue
		}
		if t, _, err := c.lookup(id); err == nil && c.linkedApp(t.Entry) == app.ClientID {
			return true
		}
	}
	return false
}

// ServeGoogleEvents keeps registrations current until the gateway stops.
func (c *Service) ServeGoogleEvents(ctx context.Context) error {
	for ctx.Err() == nil {
		scan, cancel := context.WithTimeout(ctx, 45*time.Second)
		if err := c.syncGoogleWatches(scan); err != nil && ctx.Err() == nil {
			slog.Warn("Google event check incomplete, regular checks remain active")
		}
		cancel()
		select {
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
	}
	return nil
}
