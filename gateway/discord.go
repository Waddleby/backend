package gateway

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/telemetry"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// A saved profile is not a grant. This in-memory binding exists only while
// the host runs a session for a verified user with a stored credential.
type discordLink struct {
	ctx    context.Context
	client interface {
		Account() connector.Account
		Connected() bool
		Destination(string) (connector.Resource, bool)
		Find(string) ([]discord.Match, bool)
		SendApproved(context.Context, connector.Write) connector.Receipt
	}
	cancel context.CancelFunc
	grant  string
	prefs  discord.Preferences
}

func (c *Service) detachDiscord(id string) {
	if link := c.discordLinks[id]; link != nil {
		delete(c.discordLinks, id)
		link.cancel()
	}
}
func (c *Service) discordOnline(id string) bool {
	link := c.discordLinks[id]
	return link != nil && link.client.Connected()
}

// serveDiscord binds one profile to a verified Discord user and runs its
// session. The caller supplies the observed profile revision and session
// runner. The QR sign-in described in discord_login.go is the built-in caller;
// no session material crosses the settings or paired-client APIs.
func (c *Service) serveDiscord(ctx context.Context, id, rev, owner string, run func(context.Context, *discord.Client) error) error {
	if run == nil {
		return errDenied
	}
	c.grants.Lock()
	c.mu.Lock()
	link, client, err := c.bindDiscord(ctx, id, rev, owner)
	c.mu.Unlock()
	c.grants.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		c.grants.Lock()
		defer c.grants.Unlock()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.discordLinks[id] == link {
			c.detachDiscord(id)
		}
	}()
	return run(link.ctx, client)
}

// Caller holds c.mu. Edits and removal cancel the exact old session.
func (c *Service) bindDiscord(ctx context.Context, id, rev, owner string) (*discordLink, *discord.Client, error) {
	if !c.Providers["discord"] || c.discordLinks[id] != nil {
		return nil, nil, errDenied
	}
	f, err := settings.Read[settings.File](c.accountDir("discord"), "config")
	if err != nil || rev != f.Rev {
		return nil, nil, settings.ErrConflict
	}
	i := slices.IndexFunc(f.Entries, func(e settings.Entry) bool { return e.ID == id })
	if i < 0 {
		return nil, nil, errDenied
	}
	e := f.Entries[i]
	prefs, channels, err := discord.PreferencesFor(e.Values)
	if err != nil {
		return nil, nil, err
	}
	// The same for every session of this user with these settings, so an open
	// approval survives a reconnect and a restart, but no change of either.
	link := &discordLink{grant: digest("discord/" + id + "/" + owner + "/" + f.Rev), prefs: prefs}
	exchange := func(ctx context.Context, call connector.Call) (connector.Result, error) {
		c.grants.RLock()
		defer c.grants.RUnlock()
		c.mu.Lock()
		active := c.discordLinks[id] == link
		c.mu.Unlock()
		if !active || ctx.Err() != nil || call.Event == nil && call.Gap == "" {
			return connector.Result{}, errDenied
		}
		if !link.prefs.Events {
			return connector.Result{OK: true}, nil
		}
		// Changes need the review in this gateway, never the inventory.
		call.Account.ID = id
		for i := range call.Account.Resources {
			call.Account.Resources[i].Writable = false
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		out, err := c.Store.Exchange(ctx, call)
		if call.Event != nil {
			c.Metrics.Count("discord", telemetry.Reason(err))
		}
		return out, err
	}
	consume := func(ctx context.Context, route, principal, request, digest string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		v := c.reviews[request]
		if ctx.Err() != nil || c.discordLinks[id] != link || v == nil || v.State != "running" || v.Query.Account != id || v.rev != link.grant || v.Query.Tool != discord.SendTool {
			return false
		}
		a := link.client.Account()
		w, err := discordWrite(link, v)
		if err != nil || a.ID != route || a.User != principal || w.Digest != digest {
			return false
		}
		v.State = "submitting"
		return true
	}
	client, err := discord.New(discord.Config{UserID: owner, Label: e.Name, Channels: channels, FollowNotifications: true, LimitMonitoring: len(prefs.Channels) > 0, DisableMonitoring: !prefs.Events, SendAnywhere: prefs.Anywhere(), AcknowledgeRisk: prefs.Acknowledge}, exchange, consume)
	if err != nil {
		return nil, nil, err
	}
	for _, other := range c.discordLinks {
		if other.client.Account().User == client.Account().User {
			return nil, nil, errDenied
		}
	}
	link.client = client
	link.ctx, link.cancel = context.WithCancel(ctx)
	if c.discordLinks == nil {
		c.discordLinks = make(map[string]*discordLink)
	}
	c.discordLinks[id] = link
	return link, client, nil
}

func discordWrite(link *discordLink, v *review) (connector.Write, error) {
	a := link.client.Account()
	w, err := discord.Draft(link.client, v.Query.Arguments)
	if err != nil {
		return w, err
	}
	w.ID = v.ID
	w.Binding = connector.Binding{Message: v.ID, Revision: 1, Expires: v.Expires.Unix()}
	w.Deadline = v.Expires.Truncate(time.Second)
	w.Digest = w.Fingerprint(a.ID, a.User)
	return w, nil
}

func (l *discordLink) policy() policy {
	p := policy{Rev: l.grant}
	for _, tool := range l.prefs.Tools() {
		mode := "ask"
		if tool.Read {
			mode = "allow"
		}
		p.Tools = append(p.Tools, rule{Name: tool.Name, Read: tool.Read, Description: tool.Description, Schema: json.RawMessage(tool.Schema), Fingerprint: tool.Fingerprint, Mode: mode})
	}
	return p
}

// Resolve only after decide has consumed the exact review. A provider timeout
// remains unconfirmed, so it cannot be retried via the same review.
func (c *Service) executeDiscord(ctx context.Context, t target, p policy, q turn.ToolQuery, v *review) (string, error) {
	c.mu.Lock()
	link := c.discordLinks[t.ID]
	if link == nil || link.grant != p.Rev || !link.client.Connected() {
		c.mu.Unlock()
		return "", errDenied
	}
	client := link.client
	c.mu.Unlock()
	if q.Tool == discord.ListTool && v == nil {
		var args struct{}
		if json.Unmarshal([]byte(q.Arguments), &args) != nil || !link.prefs.Publish {
			return "", errDenied
		}
		return encode(client.Account().Resources)
	}
	if q.Tool == discord.FindTool && v == nil {
		var args struct {
			Query string `json:"query"`
		}
		if json.Unmarshal([]byte(q.Arguments), &args) != nil || !link.prefs.Propose || strings.TrimSpace(args.Query) == "" || utf8.RuneCountInString(args.Query) > 100 {
			return "", errDenied
		}
		list, more := client.Find(args.Query)
		return encode(struct {
			Channels []discord.Match `json:"channels"`
			More     bool            `json:"more"`
		}{append([]discord.Match{}, list...), more})
	}
	if v == nil || q != v.Query || q.Tool != discord.SendTool {
		return "", errDenied
	}
	w, err := discordWrite(link, v)
	if err != nil {
		return "", err
	}
	if client.SendApproved(ctx, w).Outcome != "completed" {
		return "", mcpclient.TransportError(ctx.Err())
	}
	return encode(map[string]string{"state": "sent"})
}

func (c *Service) discordSetup() (*integration.AppSetup, error) {
	dir := c.accountDir("discord")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, nil
	}
	f, err := settings.Read[settings.File](dir, "config")
	if err != nil {
		return nil, err
	}
	form := discord.Form()
	setup := &integration.AppSetup{Authorization: form.Authorization, Service: "discord", Title: form.Name, Symbol: form.Symbol, Warning: form.Warning, Description: form.Description}
	for _, e := range f.Entries {
		prefs, _, err := discord.PreferencesFor(e.Values)
		if err != nil {
			return nil, err
		}
		setup.Profiles = append(setup.Profiles, integration.AppProfile{ID: e.ID, Label: e.Name, Summary: prefs.Summary(), Connected: c.discordOnline(e.ID)})
	}
	return setup, nil
}
