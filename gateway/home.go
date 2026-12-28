package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

var homeTools = func() []toolSpec {
	var specs []toolSpec
	for _, tool := range agenttools.HomeTools {
		mode := "ask"
		if tool.Read {
			mode = "allow"
		}
		specs = append(specs, toolSpec{tool.Name, mode, tool.Help, tool.Fields})
	}
	return specs
}()

// homePolicy holds only the tools the owner's choice includes. A feature that
// is off has no tool at all, so nothing can list, inspect or call it.
func homePolicy(t target, saved policy, s homeSelection) policy {
	specs := slices.DeleteFunc(slices.Clone(homeTools), func(spec toolSpec) bool {
		tool, _ := agenttools.FindHomeTool(spec.name)
		return !tool.Offered(s.Access)
	})
	p := fixedPolicy(t, saved, specs)
	for i, r := range p.Tools {
		tool, _ := agenttools.FindHomeTool(r.Name)
		p.Tools[i].attended = tool.Feature != "" && !slices.Contains(s.Unattended, tool.Feature)
	}
	if saved.Rev == "" {
		return p
	}
	// Saved permissions predate a feature turned on later. Turning it on was
	// the owner's choice, so its tools start as they would on a new account.
	for i, r := range p.Tools {
		if !slices.ContainsFunc(saved.Tools, func(old rule) bool { return old.Name == r.Name }) {
			p.Tools[i].Mode = specs[i].mode
		}
	}
	return p
}

// A selection names what the owner shared from one address. Another address
// is another home, so its selection starts empty.
type homeSelection struct {
	Rev     string            `json:"rev"`
	URL     string            `json:"url"`
	Devices map[string]string `json:"devices"` // entity ID to "read" or "control"
	// Access holds the optional features. A missing one is off. It has its own
	// file, because an older gateway refuses a selection with a field it does
	// not know and must still work after a rollback.
	Access map[string]string `json:"-"`
	// Unattended lists the features that scheduled tasks may read too. The
	// general consent for scheduled tasks is needed as well and never enough,
	// because it can be older than a feature.
	Unattended []string `json:"-"`
}

// homeAccess counts only together with the selection of the same revision.
// The selection is written last, so a failure in between turns features off.
type homeAccess struct {
	Rev        string            `json:"rev"`
	Access     map[string]string `json:"access"`
	Unattended []string          `json:"unattended,omitempty"`
}

// validUnattended accepts only features that are on, each once.
func validUnattended(access map[string]string, unattended []string) bool {
	for i, feature := range unattended {
		if access[feature] == "" || slices.Contains(unattended[:i], feature) {
			return false
		}
	}
	return true
}

type homeCursor struct {
	URL string    `json:"url"`
	At  time.Time `json:"at"`
}

func (s homeSelection) lists() (visible, controls []string) {
	for id, mode := range s.Devices {
		visible = append(visible, id)
		if mode == "control" {
			controls = append(controls, id)
		}
	}
	slices.Sort(visible)
	slices.Sort(controls)
	return visible, controls
}

type homeHost struct {
	homeLink   *homeLink
	homeWake   chan struct{}
	homeStatus map[string]string
}

// A link is one running session. Its key covers everything that decides what
// it may see, so any edit replaces it.
type homeLink struct {
	id, key string
	client  *home.Client
	cancel  context.CancelFunc
	done    chan struct{}
}

func (c *Service) homeSelection(e settings.Entry) (homeSelection, error) {
	s, err := settings.Read[homeSelection](c.policyDir(), "home-"+e.ID)
	if err != nil {
		return homeSelection{}, err
	}
	if s.URL != home.Origin(e.URL) {
		s = homeSelection{}
	}
	// Features need no shared device, so they are checked on their own.
	a, err := settings.Read[homeAccess](c.policyDir(), "home-access-"+e.ID)
	if err != nil {
		return homeSelection{}, err
	}
	if s.Rev != "" && a.Rev == s.Rev && agenttools.ValidHomeAccess(a.Access) && validUnattended(a.Access, a.Unattended) {
		s.Access, s.Unattended = a.Access, a.Unattended
	}
	return s, nil
}

func (s homeSelection) shared() map[string]string {
	if s.Devices == nil {
		return map[string]string{}
	}
	return s.Devices
}

func (s homeSelection) features() map[string]string {
	if s.Access == nil {
		return map[string]string{}
	}
	return s.Access
}

func (c *Service) homeKey(e settings.Entry, s homeSelection) string {
	return digest(strings.Join([]string{e.ID, e.URL, e.GrantID, e.Token, s.Rev}, "\x00"))
}

// Caller holds c.mu.
func (c *Service) homeEntry(id string) (settings.Entry, error) {
	f, err := settings.Read[settings.File](c.accountDir(home.ID), "config")
	if err != nil {
		return settings.Entry{}, err
	}
	i := slices.IndexFunc(f.Entries, func(e settings.Entry) bool { return e.ID == id })
	if i < 0 {
		return settings.Entry{}, errDenied
	}
	return f.Entries[i], nil
}

// Caller holds c.mu.
func (c *Service) wakeHome() {
	if c.homeWake == nil {
		c.homeWake = make(chan struct{}, 1)
	}
	select {
	case c.homeWake <- struct{}{}:
	default:
	}
}

// Caller holds c.mu. The session ends before anything else can read its
// devices. A final delivery is refused because the link is gone.
func (c *Service) dropHome() {
	if c.homeLink != nil {
		c.homeLink.cancel()
		c.homeLink = nil
	}
	c.wakeHome()
}

// RunHome keeps one session for the connected home and replaces it when the
// account or the shared devices change.
func (c *Service) RunHome(ctx context.Context) error {
	if !c.Providers[home.ID] {
		return nil
	}
	c.mu.Lock()
	c.wakeHome()
	wake := c.homeWake
	c.mu.Unlock()
	var jobs sync.WaitGroup
	defer jobs.Wait()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-ticker.C:
		}
		c.reconcileHome(ctx, &jobs)
	}
}

func (c *Service) reconcileHome(ctx context.Context, jobs *sync.WaitGroup) {
	// An edit releases mu while the worker forgets a device. Wait for it to
	// finish, or a session could start with the devices from before.
	c.grants.RLock()
	defer c.grants.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := settings.Read[settings.File](c.accountDir(home.ID), "config")
	if err != nil || ctx.Err() != nil {
		return // keep the current session through a failed read
	}
	if len(f.Entries) == 0 {
		if c.homeLink != nil {
			c.homeLink.cancel()
			c.homeLink = nil
		}
		return
	}
	e := f.Entries[0]
	selection, err := c.homeSelection(e)
	if err != nil {
		return
	}
	key := c.homeKey(e, selection)
	if c.homeLink != nil {
		if c.homeLink.key == key {
			return
		}
		c.homeLink.cancel()
		c.homeLink = nil
	}
	if c.homeStatus == nil {
		c.homeStatus = map[string]string{}
	}
	delete(c.homeStatus, e.ID)
	if len(selection.Devices) == 0 && len(selection.Access) == 0 {
		return
	}
	link := &homeLink{id: e.ID, key: key, done: make(chan struct{})}
	cursor, err := settings.Read[homeCursor](c.policyDir(), "home-cursor-"+e.ID)
	if err != nil || cursor.URL != home.Origin(e.URL) {
		cursor = homeCursor{}
	}
	visible, controls := selection.lists()
	client, err := home.New(home.Config{URL: e.URL, Token: e.Token, AllowHTTP: e.AllowHTTP, Visible: visible, Controls: controls, Access: selection.Access, Cursor: cursor.At,
		Save: func(at time.Time) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.homeLink == link {
				_ = settings.Save(c.policyDir(), "home-cursor-"+e.ID, homeCursor{URL: home.Origin(e.URL), At: at})
			}
		}})
	if err != nil {
		c.homeStatus[e.ID] = "setup"
		return
	}
	link.client = client
	run, cancel := context.WithCancel(ctx)
	link.cancel = cancel
	c.homeLink = link
	jobs.Go(func() {
		defer close(link.done)
		defer cancel()
		err := client.Run(run, c.homeExchange(link, e))
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.homeLink != link || run.Err() != nil {
			return
		}
		// Keep the ended link, so a refused token is not tried again until the
		// owner edits the account.
		if errors.Is(err, home.ErrSignIn) {
			c.homeStatus[e.ID] = "sign_in"
		}
	})
}

// The gateway decides what leaves this process. A live device never carries a
// write operation, so the worker has nothing to approve or claim.
func (c *Service) homeExchange(link *homeLink, e settings.Entry) connector.Exchange {
	return func(ctx context.Context, call connector.Call) (connector.Result, error) {
		c.grants.RLock()
		defer c.grants.RUnlock()
		c.mu.Lock()
		active := c.homeLink == link
		c.mu.Unlock()
		if !active || ctx.Err() != nil {
			return connector.Result{}, errDenied
		}
		call.Account.Label, call.Account.Context = e.Name, e.AccountContext
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return c.Store.Exchange(ctx, call)
	}
}

// Caller holds c.mu.
func (c *Service) homeClient(id string) *home.Client {
	if c.homeLink == nil || c.homeLink.id != id {
		return nil
	}
	return c.homeLink.client
}

// Caller holds c.mu. Refuse a proposal the owner could not run anyway, and
// remember the state shown on the approval.
func (c *Service) proposeHome(t target, q turn.ToolQuery) (home.Device, error) {
	client := c.homeClient(t.ID)
	if client == nil {
		return home.Device{}, home.ErrUnavailable
	}
	return client.Propose(q.Arguments)
}

func homeRefusal(err error) (string, error) { return encode(agenttools.HomeRefusal(err)) }

// finish keeps the result. An installation that still runs, or ended without a
// new version, must not be called done.
func (v *review) finish(t target, result string) {
	v.result = result
	var out struct {
		Result string `json:"result"`
	}
	if t.Service == home.ID && v.Query.Tool == agenttools.HomeInstallUpdate && json.Unmarshal([]byte(result), &out) == nil && slices.Contains([]string{"started", "accepted", "unreported"}, out.Result) {
		v.Progress = out.Result
	}
}

// refusedHome shows in settings that the token no longer works. Without shared
// devices no session would notice. A late answer to an earlier token says
// nothing about the current one. Caller holds c.mu.
func (c *Service) refusedHome(id string, client *home.Client) {
	if client != nil && c.homeClient(id) == client {
		c.homeStatus[id] = "sign_in"
	}
}

// changesHome reports a change that an optional feature offers.
func changesHome(t target, q turn.ToolQuery) bool {
	tool, _ := agenttools.FindHomeTool(q.Tool)
	return t.Service == home.ID && tool.Feature != "" && !tool.Read
}

// prepareHome checks a change against the live home. Caller must not hold c.mu,
// because this asks Home Assistant.
func (c *Service) prepareHome(ctx context.Context, t target, q turn.ToolQuery) (home.Change, error) {
	c.mu.Lock()
	client := c.homeClient(t.ID)
	c.mu.Unlock()
	if client == nil {
		return home.Change{}, home.ErrUnavailable
	}
	change, err := client.Prepare(ctx, q.Tool, q.Arguments)
	if errors.Is(err, home.ErrSignIn) {
		c.mu.Lock()
		c.refusedHome(t.ID, client)
		c.mu.Unlock()
	}
	return change, err
}

// presentHome shows a change exactly as the connector prepared it.
func presentHome(card *connector.ApprovalCard, change home.Change) {
	card.Title, card.Effect, card.Fields, card.Destructive = change.Title, change.Effect, change.Fields, change.Destructive
	card.Confirm, card.Reject = "Run once", "Don’t run"
	if change.Destructive {
		card.Confirm = change.Title
	}
}

func (c *Service) executeHome(ctx context.Context, t target, p policy, q turn.ToolQuery, state string) (string, error) {
	c.mu.Lock()
	client := c.homeClient(t.ID)
	c.mu.Unlock()
	if client == nil {
		return "", errDenied
	}
	permit := func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }
	zone, err := time.LoadLocation(c.Zone)
	if err != nil || c.Zone == "" {
		zone = time.UTC
	}
	receipt := func(r connector.Receipt) (string, error) {
		switch r.Outcome {
		case "completed":
			return encode(map[string]string{"state": "done", "result": r.Reason, "observed": r.Observed})
		case "failed":
			return "", errEventChanged // nothing ran
		}
		return "", mcpclient.TransportError(ctx.Err())
	}
	if tool, _ := agenttools.FindHomeTool(q.Tool); tool.Feature != "" {
		if !permit() {
			return "", errDenied
		}
		if !tool.Read {
			if state == "" {
				return "", errDenied // only a review carries the state the owner saw
			}
			return receipt(client.Apply(ctx, q.Tool, q.Arguments, state, permit))
		}
		out, err := client.Read(ctx, q.Tool, q.Arguments, zone)
		if errors.Is(err, home.ErrSignIn) {
			c.mu.Lock()
			c.refusedHome(t.ID, client)
			c.mu.Unlock()
			return "", homeFailure(err)
		}
		if err != nil {
			return encode(agenttools.HomeFeatureRefusal(err))
		}
		return out, nil
	}
	switch q.Tool {
	case agenttools.HomeHistory:
		var in struct {
			Device string `json:"device"`
			From   string `json:"from"`
			To     string `json:"to"`
		}
		from, to := time.Time{}, time.Time{}
		err := json.Unmarshal([]byte(q.Arguments), &in, json.RejectUnknownMembers(true))
		if err == nil {
			from, err = time.Parse(time.RFC3339, in.From)
		}
		if err == nil {
			to, err = time.Parse(time.RFC3339, in.To)
		}
		if err != nil || !permit() {
			return "", turn.GatewayFailure("arguments")
		}
		// "Until now" is often a little ahead of this clock.
		if now := time.Now(); to.After(now) && to.Before(now.Add(24*time.Hour)) {
			to = now
		}
		out, err := client.History(ctx, in.Device, from.In(zone), to.In(zone))
		if errors.Is(err, home.ErrDevice) {
			return encode(map[string]string{"state": "denied", "error": "The owner does not share this device."})
		}
		if err != nil {
			return "", homeFailure(err)
		}
		return out.JSON()
	case agenttools.HomeControl:
		if state == "" {
			return "", errDenied // only a review carries the state the owner saw
		}
		return receipt(client.Control(ctx, q.Arguments, state, permit))
	}
	return "", errDenied
}

func homeFailure(err error) error {
	switch {
	case errors.Is(err, home.ErrSignIn):
		return mcpclient.ErrSignIn
	case errors.Is(err, home.ErrRequest):
		return turn.GatewayFailure("arguments")
	}
	return mcpclient.ErrUnavailable
}

func homeApproval(card *connector.ApprovalCard, d home.Device, values connector.ApprovalFields) {
	action := values.Take("action")
	card.Title = readable(action)
	card.Confirm, card.Reject = "Run once", "Don’t run"
	card.Effect = "Home Assistant runs this action on one device."
	name := d.Name
	if name == "" {
		name = d.ID
	}
	card.Add("Device", name)
	if name != d.ID {
		card.Add("ID", d.ID)
	}
	card.Add("State now", d.State)
	var data map[string]jsontext.Value
	if json.Unmarshal([]byte(values.Take("data")), &data) == nil {
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			card.Add(readable(k), fieldText(data[k]))
		}
	}
	values.Take("device")
	domain, _, _ := strings.Cut(d.ID, ".")
	card.Destructive = slices.Contains([]string{"lock", "alarm_control_panel", "valve", "cover", "siren"}, domain)
	if domain == "button" && d.Class == "update" {
		card.Destructive = true
		card.Effect += " This button may start an update of the device. Home Assistant shows neither its version nor a backup here, and the device can be unavailable for a while."
	}
}

type homeRequest struct {
	Action  string            `json:"action"`
	ID      string            `json:"id"`
	Rev     string            `json:"rev,omitempty"`
	Devices map[string]string `json:"devices,omitempty"`
	// A client that does not know the features leaves Access out and keeps it.
	Access map[string]string `json:"access,omitzero"`
	// Unattended lists the features scheduled tasks may read. Left out, those
	// that stay on keep their choice.
	Unattended []string `json:"unattended,omitzero"`
}
type homePage struct {
	Rev     string            `json:"rev"`
	Devices map[string]string `json:"devices"`
	Access  map[string]string `json:"access"`
	// Unattended lists the features scheduled tasks may read.
	Unattended []string      `json:"unattended"`
	Choices    []home.Choice `json:"choices,omitempty"`
	// Admin tells whether the token belongs to an administrator.
	Admin *bool `json:"admin,omitempty"`
}

// Only the signed-in owner reaches this route. It is the one place that lists
// devices outside the selection.
func (c *Service) homeRoute(w http.ResponseWriter, r *http.Request) {
	var in homeRequest
	if r.Header.Get("Content-Type") != "application/json" || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 96<<10), &in, json.RejectUnknownMembers(true)) != nil {
		w.WriteHeader(400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch in.Action {
	case "list":
		c.mu.Lock()
		e, err := c.homeEntry(in.ID)
		var s homeSelection
		if err == nil {
			s, err = c.homeSelection(e)
		}
		c.mu.Unlock()
		if err != nil {
			w.WriteHeader(404)
			return
		}
		client, err := home.New(home.Config{URL: e.URL, Token: e.Token, AllowHTTP: e.AllowHTTP})
		if err != nil {
			w.WriteHeader(422)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		choices, admin, err := client.Choices(ctx)
		if errors.Is(err, home.ErrSignIn) {
			w.WriteHeader(http.StatusFailedDependency)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.MarshalWrite(w, homePage{Rev: s.Rev, Devices: s.shared(), Access: s.features(), Unattended: s.Unattended, Choices: choices, Admin: &admin})
	case "save":
		saved, err := c.saveHome(r.Context(), in)
		switch {
		case errors.Is(err, settings.ErrConflict):
			w.WriteHeader(409)
		case err != nil:
			w.WriteHeader(422)
		default:
			_ = json.MarshalWrite(w, homePage{Rev: saved.Rev, Devices: saved.shared(), Access: saved.features(), Unattended: saved.Unattended})
		}
	default:
		w.WriteHeader(400)
	}
}

func (c *Service) saveHome(ctx context.Context, in homeRequest) (homeSelection, error) {
	if len(in.Devices) > home.DeviceLimit || !agenttools.ValidHomeAccess(in.Access) {
		return homeSelection{}, settings.ErrInvalid
	}
	for id, mode := range in.Devices {
		if !home.ValidDevice(id) || mode != "read" && mode != "control" {
			return homeSelection{}, settings.ErrInvalid
		}
	}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, err := c.homeEntry(in.ID)
	if err != nil {
		return homeSelection{}, err
	}
	old, err := c.homeSelection(e)
	if err != nil {
		return homeSelection{}, err
	}
	if old.Rev != in.Rev {
		return homeSelection{}, settings.ErrConflict
	}
	removed := false
	for id := range old.Devices {
		removed = removed || in.Devices[id] == ""
	}
	next := homeSelection{Rev: rand.Text(), URL: home.Origin(e.URL), Devices: in.Devices, Access: in.Access}
	if in.Access == nil {
		next.Access = old.Access
	}
	next.Unattended = in.Unattended
	if in.Unattended == nil {
		next.Unattended = slices.DeleteFunc(slices.Clone(old.Unattended), func(feature string) bool { return next.Access[feature] == "" })
	}
	if !validUnattended(next.Access, next.Unattended) {
		return homeSelection{}, settings.ErrInvalid
	}
	// Stop first. A device the owner removed must not be reported again, and
	// its stored state and waiting changes go too. The next session starts
	// only after the new selection is saved.
	c.dropHome()
	defer c.wakeHome()
	if removed && c.Store != nil {
		if err := c.withdrawLocked(ctx, e.ID); err != nil {
			return homeSelection{}, err
		}
	}
	if err := settings.Save(c.policyDir(), "home-access-"+e.ID, homeAccess{next.Rev, next.Access, next.Unattended}); err != nil {
		return homeSelection{}, err
	}
	if err := settings.Save(c.policyDir(), "home-"+e.ID, next); err != nil {
		// The earlier choice stays valid. If this fails too, features are off.
		_ = settings.Save(c.policyDir(), "home-access-"+e.ID, homeAccess{old.Rev, old.Access, old.Unattended})
		return homeSelection{}, err
	}
	c.reviewChanged()
	return next, nil
}
