package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/connector/home"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

type gatewayState struct {
	incomplete       map[string]bool
	journal          reviewJournal
	eventPreviews    map[eventKey]eventPreview
	challengesByHook map[string]hookChallenge
	// Provider failures are transient and specific to an account grant.
	accessIssues map[string]string
	oauth        oauthCache
	reviews      map[string]*review
}
type rule struct {
	Locked string `json:"locked,omitempty"`
	mcpclient.Tool
	Mode string `json:"mode"`
	// attended keeps a read from scheduled tasks, whatever the account allows.
	attended bool
}
type policy struct {
	MeetEvents bool      `json:"meetEvents,omitzero"`
	Hook       string    `json:"hook,omitempty"`
	SigningKey string    `json:"signingKey,omitempty"`
	NotesRev   string    `json:"notesRev,omitempty"`
	Notes      string    `json:"notes,omitempty"`
	FastUntil  time.Time `json:"fastUntil,omitzero"`
	Binding    string    `json:"binding"`
	Rev        string    `json:"rev"`
	Tools      []rule    `json:"tools"`
	Automation bool      `json:"automation"`
	Poll       bool      `json:"poll"`
}
type review struct {
	creating  bool
	reserving bool
	sources   map[string]string
	restored  bool
	Workflow  bool   `json:"workflow,omitzero"`
	OriginID  string `json:"originId,omitempty"`
	EditField string `json:"editField,omitempty"`
	returned  bool
	// own are writes of this gateway that the subject already has.
	own  []string
	etag string
	// Root is the owner message behind a chain of follow-ups.
	Root string `json:"root,omitempty"`
	// Asked orders the actions of one decision. Pip asks for what comes first
	// before what depends on it.
	Asked time.Time `json:"asked,omitzero"`
	// Order is when the first of these was asked for, if the owner asked again.
	// What depends on it still comes after it.
	Order time.Time `json:"order,omitzero"`
	// Seen is what the gateway read about the subject when Pip asked.
	Seen *sighting `json:"seen,omitempty"`
	// Same is a digest of what Pip asked for, before the owner changed a word.
	Same string `json:"same,omitempty"`
	// Warnings name what is unusual. They are kept only while it is open.
	Warnings []integration.PromptWarning `json:"warnings,omitempty"`
	// Remind is when the owner may be told once more that this still waits.
	Remind time.Time `json:"remind,omitzero"`
	// Replaces is the ended request this one asks for again.
	Replaces string `json:"replaces,omitempty"`
	// Changes says what was different when the owner approved.
	Changes  string                 `json:"changes,omitempty"`
	Card     connector.ApprovalCard `json:"card"`
	Provider string                 `json:"provider"`
	origin   string
	ID       string         `json:"id"`
	Label    string         `json:"label"`
	Service  string         `json:"service"`
	Query    turn.ToolQuery `json:"query"`
	Expires  time.Time      `json:"expires"`
	Settled  time.Time      `json:"settled,omitzero"`
	State    string         `json:"state"`
	// Progress says how far an installation got if it is not simply done, that
	// Pip withdrew a denied request, or why a changed one did not run.
	Progress string `json:"progress,omitempty"`
	// Subject replaces the first field of a card wherever a model or the
	// journal of settled approvals gets it.
	Subject string `json:"subject,omitempty"`
	// Via is the service that sends it, if that is not Service.
	Via                string `json:"via,omitempty"`
	topic, rev, result string
}
type account struct {
	MeetEvents      bool                    `json:"meetEvents,omitzero"`
	EventsAvailable bool                    `json:"eventsAvailable,omitzero"`
	Events          string                  `json:"events,omitempty"`
	Fixed           bool                    `json:"fixed,omitzero"`
	Hook            string                  `json:"hook,omitempty"`
	Signed          bool                    `json:"signed,omitzero"`
	Pending         bool                    `json:"pending,omitzero"`
	Notes           string                  `json:"notes,omitempty"`
	AccessIssue     string                  `json:"accessIssue,omitempty"`
	Status          *integration.PollStatus `json:"pollStatus,omitzero"`
	FastUntil       time.Time               `json:"fastUntil,omitzero"`
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	Service         string                  `json:"service"`
	Rev             string                  `json:"rev"`
	Automation      bool                    `json:"automation"`
	Poll            bool                    `json:"poll"`
	Tools           []rule                  `json:"tools"`
	// Devices counts what the owner picked from one home. It is missing while
	// the whole home is shared, except for a number of areas and devices.
	Devices    *int `json:"devices,omitempty"`
	AllDevices bool `json:"allDevices,omitzero"`
	Exceptions int  `json:"exceptions,omitzero"`
	// Connection is offline or setup while a home cannot be followed.
	Connection string `json:"connection,omitempty"`
	// Review means that something stays hidden until the owner looks at it.
	Review bool `json:"review,omitzero"`
	// Projects counts what the owner shared from one T3 Code server. Its
	// sign-in ends at Expires and cannot be renewed.
	Projects *int       `json:"projects,omitempty"`
	Expires  *time.Time `json:"expires,omitempty"`
}
type gatewayEdit struct {
	MeetEvents bool              `json:"meetEvents,omitzero"`
	Webhook    *bool             `json:"webhook,omitzero"`
	Secret     string            `json:"secret,omitempty"`
	Notes      string            `json:"notes,omitempty"`
	Fast       *bool             `json:"fast,omitzero"`
	Action     string            `json:"action"`
	ID         string            `json:"id"`
	Rev        string            `json:"rev"`
	Modes      map[string]string `json:"modes,omitempty"`
	Automation bool              `json:"automation"`
	Poll       bool              `json:"poll"`
}

var errDenied = errors.New("MCP operation unavailable")

func (c *Service) policyDir() string { return filepath.Join(c.Root, "mcp") }
func (c *Service) policy(t target) (policy, error) {
	if c.withdrawing != "" && (c.withdrawing == t.ID || c.withdrawing == t.Entry.ID || c.withdrawing == t.Entry.ID+"."+turn.HomeShared) {
		return policy{}, errDenied
	}
	if t.Service == "discord" {
		l := c.discordLinks[t.ID]
		if l == nil || l.grant != t.Entry.GrantID {
			return policy{}, errDenied
		}
		return l.policy(), nil
	}
	p, err := settings.Read[policy](c.policyDir(), "permissions-"+t.ID)
	if err != nil {
		return policy{}, err
	}
	if t.Service == "slack" {
		if p.Rev != "" && p.Binding != t.binding() {
			p = policy{Binding: t.binding(), Rev: "unconfigured-" + t.binding()[:16]}
		}
		return fixedPolicy(t, p, slackTools), nil
	}
	if t.Service == home.ID {
		selection, err := c.homeSelection(t.Entry)
		if err != nil {
			return policy{}, err
		}
		if p.Rev != "" && p.Binding != t.binding() {
			// Keep the owner's restrictions across an edit, never the consent to
			// use this account unattended.
			p.Poll, p.Automation, p.Binding = false, false, t.binding()
			p.Rev = digest(p.Rev + "|" + p.Binding)
		}
		p = homePolicy(t, p, selection)
		// A changed selection also ends every open approval.
		p.Rev = digest(p.Rev + "|" + selection.Rev)
		return p, nil
	}
	if t.Service == t3code.ID {
		selection, err := c.codingSelection(t.Entry)
		if err != nil {
			return policy{}, err
		}
		if p.Rev != "" && p.Binding != t.binding() {
			p.Automation, p.Binding = false, t.binding()
			p.Rev = digest(p.Rev + "|" + p.Binding)
		}
		p = fixedPolicy(t, p, codingTools)
		// Another selection of projects is another permission.
		p.Rev = digest(p.Rev + "|" + selection.Rev)
		return p, nil
	}
	if daily.Known(t.Service) {
		if p.Rev != "" && p.Binding != t.binding() {
			// Keep explicit tool restrictions across profile edits. A new
			// location or mailbox needs fresh consent for unattended reads.
			p.Poll, p.Automation, p.FastUntil = false, false, time.Time{}
			p.Binding = t.binding()
			p.Rev = digest(p.Rev + "|" + p.Binding)
		}
		p = fixedPolicy(t, p, dailyTools[t.Service])
		if t.Entry.TravelRev != "" {
			p.Rev = digest(p.Rev + "|" + t.Entry.TravelRev)
		}
		return p, nil
	}
	if googleService(t.Service) {
		if p.Rev != "" && p.Binding != t.binding() {
			return googlePolicy(t, policy{Binding: t.binding(), Rev: "unconfigured-" + t.binding()[:16]}), nil
		}
		return googlePolicy(t, p), nil
	}
	if p.Binding != t.binding() {
		return policy{}, nil
	}
	return p, nil
}
func (c *Service) lookup(id string) (target, policy, error) {
	targets, err := c.targets()
	if err == nil {
		for _, t := range targets {
			if t.ID == id {
				p, e := c.policy(t)
				return t, p, e
			}
		}
	}
	return target{}, policy{}, errDenied
}
func (c *Service) current(t target, rev string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now, p, e := c.lookup(t.ID)
	return e == nil && p.Rev == rev && now.binding() == t.binding()
}
func notesTool(name string) bool {
	return name == "read_file_content" || name == "search_files" || name == "read_meet_transcript"
}
func permitted(t target, p policy, q turn.ToolQuery, auto bool) (rule, bool) {
	for _, r := range p.Tools {
		if r.Name != q.Tool || r.Locked != "" || t.restriction(r.Tool) != "" {
			continue
		}
		if r.Mode == "ask" && !auto || r.Mode == "allow" && r.Read && t.read(r.Tool) && (!auto || p.Automation && !r.attended) {
			return r, true
		}
	}
	return rule{}, false
}
func encode(v any) (string, error) { data, err := json.Marshal(v); return string(data), err }
func (c *Service) prune() {
	if c.reviews == nil {
		c.reviews = map[string]*review{}
	}
	for k, item := range c.eventPreviews {
		if time.Now().After(item.until) {
			delete(c.eventPreviews, k)
		}
	}
	// Expiry must never turn a partial group into a successful one. Keep a
	// veto for as long as any sibling is still present.
	live := map[string]bool{}
	active := map[string]bool{}
	for _, v := range c.reviews {
		live[v.origin] = true
		if v.State == "pending" || v.State == "running" || v.State == "submitting" {
			active[v.family()] = true
		}
	}
	for origin := range c.incomplete {
		if !live[origin] {
			delete(c.incomplete, origin)
		}
	}
	for id, v := range c.reviews {
		if v.creating || v.reserving {
			continue
		}
		lostSource := v.State == "pending" && !c.validWorkflowSources(v.topic, v.sources)
		if v.State == "running" || v.State == "submitting" || !lostSource && time.Now().Before(v.Expires) {
			continue
		}
		switch {
		case v.State == "pending":
			c.Metrics.Review("expired")
			ended := v.Expires
			v.State = "expired"
			if v.settle(); v.renewable() && !lostSource {
				// The worker counts from the deadline as well.
				v.Settled, v.Expires = ended, ended.Add(aDay)
			}
			c.reviewChanged()
		case v.origin != "" && active[v.family()] && c.Resume != nil:
			// The receipts of a group stay together while one of it is open.
			v.result = ""
			if v.State != "completed" {
				v.Query.Arguments = ""
			}
			v.Expires = time.Now().UTC().Add(10 * time.Minute)
		default:
			if v.State != "completed" && v.Progress != "withdrawn" {
				c.blockResume(v.origin)
			}
			delete(c.reviews, id)
		}
	}
}

// Caller holds c.mu, just as for the regular scheduled catalog.
func (c *Service) firstReview() (map[string]string, error) {
	targets, err := c.targets()
	if err != nil {
		return nil, err
	}
	routes := make(map[string]string)
	for _, t := range targets {
		p, err := c.policy(t)
		if err != nil {
			return nil, err
		}
		if !p.Automation || p.Rev == "" || t.Service == "gmail" && !p.Poll {
			continue
		}
		for _, r := range p.Tools {
			if _, ok := permitted(t, p, turn.ToolQuery{Tool: r.Name}, true); ok {
				routes[t.ID] = p.Rev
				break
			}
		}
	}
	return routes, nil
}

func (c *Service) list(scope turn.Scope) (string, error) {
	targets, err := c.targets()
	if err != nil {
		return "", err
	}
	var entries []turn.ToolAccount
	for _, t := range targets {
		p, err := c.policy(t)
		if err != nil {
			continue
		}
		if len(scope.Routes) > 0 && (p.Rev == "" || scope.Routes[t.ID] != p.Rev || (scope.Calendar != "" && t.ID == scope.Calendar)) {
			continue
		}
		a := turn.ToolAccount{ID: t.ID, Name: t.Name, Service: t.Service, Poll: p.Poll}
		a.Principal = t.Entry.GrantID
		if !scope.Scheduled && scope.Topic != "" && scope.Resume == "" {
			a.Revision = workflowVersion(t, p)
		}
		if scope.Scheduled && scope.Topic == "" {
			a.Revision = p.Rev
			// Only the worker's checks receive it. A model never does.
			a.Address = c.addresses[t.Entry.GrantID].value
			if p.Notes != "" {
				if _, drive, err := c.lookup(p.Notes); err == nil && drive.Rev == p.NotesRev {
					a.Notes, a.NotesRev = p.Notes, p.NotesRev
				}
			}
			a.FastUntil = p.FastUntil
			a.Departures = t.departures()
			if trip := t.Entry.Watch; trip != nil {
				dep, _ := time.Parse(time.RFC3339, trip.Departure)
				end, _ := time.Parse(time.RFC3339, trip.Arrival)
				if time.Now().After(dep.Add(-time.Hour)) && time.Now().Before(end) {
					a.FastUntil = end
				}
			}
		}
		for _, r := range p.Tools {
			if scope.Resume != "" && !c.resumeAllowed(scope, turn.ToolQuery{Account: t.ID, Tool: r.Name}, r, p.Rev) {
				continue
			}
			if scope.Calendar != "" && !notesTool(r.Name) {
				continue
			}
			if _, ok := permitted(t, p, turn.ToolQuery{Tool: r.Name}, scope.Scheduled); ok && (!scope.ReadOnly || r.Mode == "allow") {
				if r.Mode == "ask" {
					a.Review = append(a.Review, r.Name)
				} else {
					a.Read = append(a.Read, r.Name)
				}
			}
		}
		if len(a.Read)+len(a.Review) > 0 || !scope.ReadOnly && !scope.Scheduled && scope.Resume == "" && a.Principal != "" {
			entries = append(entries, a)
		}
	}
	return encode(entries)
}

// Only the worker's scoped callback reaches this method. There is no model
// operation for authorizing a call, configuring a destination or changing a rule.
func (c *Service) Invoke(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (string, error) {
	return c.invoke(ctx, scope, q, "")
}

// invoke also serves the owner who asks for an ended request again. replaces
// is its ID.
func (c *Service) invoke(ctx context.Context, scope turn.Scope, q turn.ToolQuery, replaces string) (_ string, callErr error) {
	timer := c.Metrics.Request(q.Action)
	// Everything below compares requests, and this says nothing about what one
	// does. It only adds a warning.
	elsewhere := q.Elsewhere
	q.Elsewhere = false
	var outcome string
	defer func() {
		if outcome == "" {
			outcome = gatewayOutcome(ctx, callErr)
		}
		timer.Finish(outcome)
	}()
	c.mu.Lock()
	c.prune()
	if len(scope.Routes) > 0 {
		if !scope.Scheduled || scope.Topic == "" {
			c.mu.Unlock()
			return "", errDenied
		}
		if scope.Calendar != "" {
			t, p, e := c.lookup(scope.Calendar)
			if e != nil || t.Service != "calendar" || !p.Poll || p.Notes == "" || p.Rev != scope.Routes[t.ID] || p.NotesRev != scope.Routes[p.Notes] || q.Action != "list_mcp_tools" && (q.Account != p.Notes || !notesTool(q.Tool)) {
				c.mu.Unlock()
				return "", errDenied
			}
		}
	}
	if q.Action == "list_mcp_tools" {
		defer c.mu.Unlock()
		return c.list(scope)
	}
	if q.Action == turn.OfferTools {
		defer c.mu.Unlock()
		return c.offers(scope, q)
	}
	if q.Action == "mcp_result" {
		defer c.mu.Unlock()
		if scope.ReadOnly {
			return "", errDenied
		}
		if q.Tool == "" && scope.Topic != "" && !scope.Scheduled && scope.Resume == "" {
			type summary struct{ ID, Account, Tool, State, Title, About string }
			var list []summary
			lookup := c.linkLookup()
			for _, v := range c.reviews {
				if !v.creating && v.topic == scope.Topic {
					_, p, err := lookup(v.Query.Account)
					if err == nil && v.rev == p.Rev {
						list = append(list, summary{v.ID, v.Query.Account, v.Query.Tool, v.told(), v.Card.Title, v.line()})
					}
				}
			}
			return encode(list)
		}
		v := c.reviews[q.Tool]
		if scope.Scheduled || scope.Topic == "" || v == nil || v.creating || v.topic != scope.Topic || scope.Resume != "" && v.origin != scope.Resume || scope.StepRevision != "" && (!v.Workflow || v.restored || v.State != "completed") {
			return "", errDenied
		}
		owner, p, err := c.lookup(v.Query.Account)
		if err != nil || v.rev != p.Rev {
			return "", errDenied
		}
		return encode(map[string]string{"state": v.told(), "result": c.recognize(scope, owner, p, v.Query, v.result)})
	}
	if q.Action == turn.Withdraw {
		defer c.mu.Unlock()
		return c.withdraw(ctx, scope, q.Tool)
	}
	t, p, err := c.lookup(q.Account)
	r, ok := permitted(t, p, q, scope.Scheduled)
	if err != nil || !ok || scope.ReadOnly && (r.Mode != "allow" || scope.StepRevision != "") || len(scope.Routes) > 0 && (p.Rev == "" || scope.Routes[t.ID] != p.Rev) || scope.Scheduled && scope.Topic == "" && (!t.workerRead(p, q) || scope.PollRevision == "" || scope.PollRevision != p.Rev) {
		c.mu.Unlock()
		return "", errDenied
	}
	if scope.StepRevision != "" && (!c.validWorkflowSources(scope.Topic, scope.WorkflowSources) || workflowVersion(t, p) != scope.StepRevision || scope.Scheduled || !integration.ValidID(scope.Origin)) {
		c.mu.Unlock()
		return "", errDenied
	}
	if scope.Resume != "" && !c.resumeAllowed(scope, q, r, p.Rev) {
		c.mu.Unlock()
		return "", errDenied
	}
	welcome := scope.Scheduled && scope.Topic != "" && len(scope.Routes) > 0 && scope.Calendar == ""
	if q.Action == turn.WelcomeInbox || welcome && t.Service == "gmail" {
		if q.Action != turn.WelcomeInbox || !welcome || !p.Poll || t.Service != "gmail" || q.Tool != "search_threads" || q.Arguments != "" {
			c.mu.Unlock()
			return "", errDenied
		}
		c.mu.Unlock()
		result, err := c.execute(ctx, t, p, r, q)
		if !c.current(t, p.Rev) {
			return "", errDenied
		}
		return result, err
	}
	if q.Action == turn.GmailPoll || q.Action == turn.GmailSenderCheck || q.Action == turn.CalendarPoll {
		if !scope.Scheduled || scope.Topic != "" || (q.Action != turn.CalendarPoll && t.Service != "gmail") || (q.Action == turn.CalendarPoll && t.Service != "calendar") || !p.Poll || r.Mode != "allow" || len(q.Arguments) > 8192 {
			c.mu.Unlock()
			return "", errDenied
		}
		c.mu.Unlock()
		result, err := c.execute(ctx, t, p, r, q)
		if err != nil {
			return "", err
		}
		if !c.current(t, p.Rev) {
			return "", errDenied
		}
		c.learnAddress(ctx, t, p)
		return result, nil
	}
	if q.Action == turn.SentPoll {
		// Reading the owner's own words needs the same permission as reading
		// any message without asking.
		if !scope.Scheduled || scope.Topic != "" || len(q.Arguments) > 16384 || !t.requestsAllowed(p, q.Tool) {
			c.mu.Unlock()
			return "", errDenied
		}
		c.mu.Unlock()
		result, err := c.execute(ctx, t, p, r, q)
		if err == nil && !c.current(t, p.Rev) {
			return "", errDenied
		}
		return result, err
	}
	if q.Action == "inspect_mcp_tool" {
		c.mu.Unlock()
		return encode(r)
	}
	if q.Ahead && (r.Mode != "allow" || !r.Read || !t.read(r.Tool)) {
		c.mu.Unlock()
		return "", turn.OutOfTurn
	}
	var args map[string]any
	if q.Action != "call_mcp_tool" || len(q.Arguments) > 8192 || json.Unmarshal([]byte(q.Arguments), &args) != nil || args == nil {
		c.mu.Unlock()
		return "", errDenied
	}
	if t.Service == "slack" {
		if _, err := slackArgs(q.Tool, q.Arguments); err != nil {
			c.mu.Unlock()
			return "", errDenied
		}
	}
	if t.Service == "discord" && q.Tool == discord.SendTool {
		if _, err := discord.Draft(c.discordLinks[t.ID].client, q.Arguments); err != nil {
			c.mu.Unlock()
			return "", errDenied
		}
	}
	var device home.Device
	if t.Service == home.ID && q.Tool == agenttools.HomeControl {
		if device, err = c.proposeHome(t, q); err != nil {
			c.mu.Unlock()
			outcome = gatewayOutcome(ctx, err)
			return homeRefusal(err)
		}
	}
	// Nothing decided so far may be trusted after waiting without the lock. The
	// account can change, and the input of a workflow step can expire.
	unchanged := func() bool {
		latest, now, e := c.lookup(t.ID)
		return e == nil && now.Rev == p.Rev && latest.binding() == t.binding() &&
			(scope.StepRevision == "" || c.validWorkflowSources(scope.Topic, scope.WorkflowSources)) &&
			(scope.Resume == "" || c.resumeAllowed(scope, q, r, p.Rev))
	}
	var change home.Change
	if changesHome(t, q) {
		c.mu.Unlock()
		change, err = c.prepareHome(ctx, t, q)
		c.mu.Lock()
		if !unchanged() {
			c.mu.Unlock()
			return "", errDenied
		}
		if errors.Is(err, home.ErrSignIn) {
			c.mu.Unlock()
			return "", homeFailure(err)
		}
		if err != nil {
			c.mu.Unlock()
			outcome = gatewayOutcome(ctx, err)
			return encode(agenttools.HomeFeatureRefusal(err))
		}
	}
	if googleService(t.Service) {
		if _, e := parseGoogle(t.Service, q.Tool, q.Arguments); e != nil {
			c.mu.Unlock()
			return "", errGoogleArguments
		}
	}
	var draft proposal
	if t.Service == "calendar" && q.Tool == proposeTime {
		c.mu.Unlock()
		draft, err = c.prepareProposal(ctx, t, p, q)
		c.mu.Lock()
		if !unchanged() {
			err = errDenied
		}
		if err != nil {
			c.mu.Unlock()
			if reason, ok := errors.AsType[noProposal](err); ok {
				outcome = "policy"
				return refused(string(reason), "")
			}
			return "", err
		}
	}
	if r.Mode == "ask" && t.Service == "gmail" && editableField(t.Service, q.Tool) != "" && c.addresses[t.Entry.GrantID].value == "" {
		// The hour between two attempts is for scheduled checks, not for this.
		delete(c.addresses, t.Entry.GrantID)
		c.mu.Unlock()
		c.learnAddress(ctx, t, p)
		c.mu.Lock()
		if !unchanged() {
			c.mu.Unlock()
			return "", errDenied
		}
	}
	var seen *sighting
	switch {
	case draft.version != "":
		seen = &sighting{Card: true, Version: draft.version, ends: earliest(time.Now(), draft.to, draft.start)}
	case change.State != "":
		seen = &sighting{Card: true, Version: change.State}
	case !r.Read && (r.Mode == "ask" || scope.StepRevision != ""):
		c.mu.Unlock()
		// A failed look only means that a later change cannot be noticed.
		found, e := c.look(ctx, t, p, q, nil)
		c.mu.Lock()
		if !unchanged() {
			c.mu.Unlock()
			return "", errDenied
		}
		if e == nil {
			seen = found
		}
		if seen != nil && seen.gone {
			c.mu.Unlock()
			outcome = "changed"
			return refused(seen.note, "")
		}
		if seen != nil && seen.event.ID != "" {
			calendar, _ := args["calendarId"].(string)
			c.cachePreviews(t.ID, p.Rev, scope.Topic, calendarID(calendar), []eventContext{seen.event})
		}
	}
	if r.Mode == "ask" || scope.StepRevision != "" {
		c.mu.Unlock()
		warnings := c.warn(ctx, t, r, q, seen, elsewhere)
		c.mu.Lock()
		if !unchanged() {
			c.mu.Unlock()
			return "", errDenied
		}
		defer c.mu.Unlock()
		if scope.Topic == "" || len(c.reviews) >= maxKept {
			if scope.Topic != "" {
				outcome = "full"
			}
			return "", errDenied
		}
		for _, v := range c.reviews {
			if scope.StepRevision != "" && v.origin == scope.Origin {
				if q == v.Query && v.State == "pending" && !v.creating && !v.reserving {
					outcome = "pending"
					return pending(v)
				}
				return "", errDenied
			}
			if v.topic == scope.Topic && q == v.Query && v.rev == p.Rev && v.State == "pending" {
				if v.creating || v.reserving || scope.StepRevision != "" {
					return "", errDenied
				}
				outcome = "pending"
				return pending(v)
			}
		}
		if t.Service == "calendar" && scope.StepRevision == "" {
			for _, v := range c.reviews {
				if v.State == "pending" && v.topic == scope.Topic && invitation(q) != "" && invitation(v.Query) == invitation(q) {
					return refused("Another answer to this invitation still waits for approval. If the owner wants this one instead, withdraw that one first.", v.ID)
				}
				if draft.repeats(v) {
					return refused("The same proposal was already requested. It is "+v.State+". Do not send it twice.", v.ID)
				}
			}
		}
		provider := settings.Definition(t.Service).Name
		if provider == "" {
			provider = "MCP"
		}
		origin := scope.Origin
		if !integration.ValidID(origin) {
			origin = ""
		}
		if why := c.crowded(cmp.Or(scope.Resume, origin)); why != "" {
			outcome = "full"
			return refused(why+" Make no more requests now. Tell the owner once which ones are missing.", "")
		}
		v := &review{Asked: time.Now().UTC(), Replaces: replaces, Workflow: scope.StepRevision != "", sources: scope.WorkflowSources, ID: integration.NewID(), Label: t.Name, Service: t.Service, Provider: provider, Card: c.present(t, p, r, q, scope.Topic), Query: q, Expires: deadline(time.Now(), lifetime(t, r, scope.StepRevision != "", seen), seen), State: "pending", topic: scope.Topic, origin: origin, rev: p.Rev}
		if t.Service == "calendar" && !r.Read {
			calendar, _ := args["calendarId"].(string)
			event, _ := args["eventId"].(string)
			cached := c.eventPreviews[eventKey{t.ID, p.Rev, scope.Topic, calendarID(calendar), event}]
			if time.Now().Before(cached.until) {
				v.etag = cached.ETag
			}
		}
		if t.Service == "gmail" && q.Tool == "update_draft" {
			removes := unreadDraft
			if seen != nil {
				removes = seen.removes
			}
			if removes != "" {
				v.Card.Fields = slices.Insert(v.Card.Fields, 0, connector.ApprovalField{Label: removesField, Value: removes})
			}
		}
		if v.Seen = seen; seen != nil {
			v.etag = cmp.Or(seen.etag, v.etag)
			if seen.file != "" {
				// These two have a field for the new name.
				label := cmp.Or(map[string]string{"update_file": "Current name", "copy_file": "Copy of"}[q.Tool], "File")
				v.Card.Fields = slices.Insert(v.Card.Fields, 0, connector.ApprovalField{Label: label, Value: seen.file})
			}
			if seen.guests > 0 && !r.Read && q.Tool != "respond_to_event" {
				v.Card.Add("Guests", strconv.Itoa(seen.guests)+map[bool]string{true: " person gets a message", false: " people get a message"}[seen.guests == 1])
			}
		}
		if device.State != "" {
			v.etag = device.State
		}
		if change.State != "" {
			v.etag, v.Subject = change.State, change.Subject
			presentHome(&v.Card, change)
		}
		if draft.version != "" {
			v.etag, v.Card, v.Via, v.Provider, v.Label = draft.version, draft.card, "gmail", settings.Definition("gmail").Name, draft.sender.Name
		}
		// Never offer a deadline beyond that of an input the step used.
		for id := range v.sources {
			if deadline := c.reviews[id].Expires; deadline.Before(v.Expires) {
				v.Expires = deadline
			}
		}
		v.Same = same(q)
		if old := c.reviews[replaces]; old != nil {
			v.Order, v.Root = old.order(), old.Root
		}
		if scope.Resume != "" {
			v.Root = c.family(scope.Resume)
		}
		v.Warnings = warnings
		v.Remind = reminder(time.Now(), v)
		v.OriginID = origin
		v.EditField = editableField(t.Service, q.Tool)
		// Reserve capacity and deduplicate the request while the worker journals it.
		// The owner cannot see or approve it until persistence succeeds.
		v.creating = true
		c.reviews[v.ID] = v
		c.mu.Unlock()
		err = c.record(ctx, "", v)
		c.mu.Lock()
		v.creating = false
		if err != nil {
			delete(c.reviews, v.ID)
			return "", err
		}
		if c.reviews[v.ID] != v {
			return "", errDenied
		}
		c.reviewChanged()
		if c.ReviewChanged != nil {
			time.AfterFunc(time.Until(v.Expires), c.reviewChanged)
		}
		outcome = "pending"
		return pending(v)
	}
	c.mu.Unlock()
	if daily.Known(t.Service) && scope.Scheduled {
		timer := c.Metrics.Provider(t.Service, false)
		result, err := c.dailyRead(ctx, t, p, q, true)
		timer.Finish(gatewayOutcome(ctx, err))
		if err != nil {
			return "", err
		}
		return encode(result)
	}
	result, err := c.execute(ctx, t, p, r, q)
	if err != nil {
		if !scope.Scheduled && googleService(t.Service) {
			outcome = gatewayOutcome(ctx, err)
			if errors.Is(err, mcpclient.ErrServiceDisabled) {
				return encode(map[string]string{"state": "denied", "error": "Enable this API in the Google Cloud OAuth project. Do not retry or switch accounts."})
			}
			if errors.Is(err, mcpclient.ErrAccessDenied) {
				return encode(map[string]string{"state": "denied", "error": "Google denied access. Check the API and Workspace policy in the OAuth project. Do not retry or switch accounts."})
			}
			if errors.Is(err, mcpclient.ErrSignIn) {
				return encode(map[string]string{"state": "unavailable", "error": "Reconnect this Google account in Settings."})
			}
		}
		return "", err
	}
	if scope.Scheduled && scope.Topic == "" {
		c.learnAddress(ctx, t, p)
		if t.Service == "github" && q.Tool == turn.PollTool("github") {
			result = c.markSettled(ctx, t, p, result)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	latest, policy, err := c.lookup(t.ID)
	if err != nil || policy.Rev != p.Rev || latest.binding() != t.binding() {
		return "", errDenied
	}
	if r.Read {
		if (t.Service == "calendar" || t.Service == "tasks") && !scope.Scheduled {
			c.rememberEvents(scope.Topic, p, q, result)
		}
		result = c.recognize(scope, t, p, q, result)
	}
	return result, nil
}
func pending(v *review) (string, error) {
	return encode(map[string]string{"state": "pending", "reviewId": v.ID, "instructions": "The owner can review this request in chat or For You on Mac, iPhone and web. Nothing has run. Use mcp_result after review."})
}
func (c *Service) execute(ctx context.Context, t target, p policy, r rule, q turn.ToolQuery) (string, error) {
	return c.executeVersion(ctx, t, p, r, q, "")
}
func (c *Service) executeVersion(ctx context.Context, t target, p policy, r rule, q turn.ToolQuery, etag string) (result string, err error) {
	timer := c.Metrics.Provider(t.Service, false)
	defer func() { timer.Finish(gatewayOutcome(ctx, err)) }()
	if daily.Known(t.Service) {
		out, e := c.dailyRead(ctx, t, p, q, false)
		if e != nil {
			return "", e
		}
		return encode(out)
	}
	if t.Service == "discord" {
		return c.executeDiscord(ctx, t, p, q, nil)
	}
	if t.Service == home.ID {
		return c.executeHome(ctx, t, p, q, etag)
	}
	if t.Service == t3code.ID {
		return c.executeCoding(ctx, t, p, q)
	}
	if googleService(t.Service) || t.Service == "slack" {
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.accessIssues == nil {
				c.accessIssues = map[string]string{}
			}
			key := t.binding()
			switch {
			case errors.Is(err, mcpclient.ErrSignIn):
				c.accessIssues[key] = "sign_in"
			case errors.Is(err, mcpclient.ErrServiceDisabled):
				c.accessIssues[key] = "service_disabled"
			case errors.Is(err, mcpclient.ErrAccessDenied):
				c.accessIssues[key] = "denied"
			case err == nil:
				delete(c.accessIssues, key)
			}
		}()
	}
	if q.Action == turn.SentPoll && t.Service != "gmail" {
		rows, e := c.openRequests(ctx, t, p, q)
		if e != nil {
			return "", e
		}
		return encode(rows)
	}
	if t.Service == "slack" {
		return c.executeSlack(ctx, t, p, q)
	}
	if t.Service == "calendar" && q.Tool == proposeTime {
		return c.sendProposal(ctx, t, p, q, etag)
	}
	if googleService(t.Service) {
		token, e := c.accountToken(ctx, t)
		if e != nil {
			return "", e
		}
		reader := googleReader{token: token, ifMatch: etag, current: func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }}
		if t.Service == "gmail" {
			reader.codes = c.loginCodes(ctx)
		}
		if q.Action == turn.CalendarPoll {
			return reader.calendar(ctx, q.Arguments, p.Notes != "", c.wantsPlaces(), c.calendarGuests(t, p))
		}
		if q.Action == turn.SentPoll {
			rows, e := reader.unanswered(ctx, time.Now())
			if e != nil {
				return "", e
			}
			return encode(rows)
		}
		if q.Action == turn.WelcomeInbox {
			return reader.welcomeInbox(ctx, time.Now())
		}
		if q.Action == turn.GmailSenderCheck {
			return reader.checkSender(ctx, q.Arguments)
		}
		if q.Action != turn.GmailPoll {
			return reader.google(ctx, t.Service, q.Tool, q.Arguments, c.Zone)
		}
		var in turn.GmailRequest
		if json.Unmarshal([]byte(q.Arguments), &in, json.RejectUnknownMembers(true)) != nil {
			return "", errDenied
		}
		page, e := reader.page(ctx, in)
		if e != nil {
			return "", e
		}
		return encode(page)
	}
	remote, err := c.connect(ctx, t)
	if err != nil {
		return "", err
	}
	defer remote.Close()
	permit := func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }
	fingerprint := r.Fingerprint
	if r.Mode == "allow" && workApps[t.Service].reads(r.Name) {
		// The model only ever sees the saved definition. A reworded official
		// read must not stop checks until the owner refreshes the tools.
		fingerprint = ""
	}
	return remote.Invoke(ctx, r.Name, fingerprint, q.Arguments, permit)
}

func (c *Service) changePolicy(ctx context.Context, in gatewayEdit) error {
	c.mu.Lock()
	t, p, err := c.lookup(in.ID)
	c.mu.Unlock()
	if err != nil || p.Rev != in.Rev {
		return settings.ErrConflict
	}
	if t.Service == "discord" {
		return errDenied
	}
	switch in.Action {
	case "discover":
		if daily.Known(t.Service) || googleService(t.Service) || t.Service == "slack" || t.Service == home.ID || t.Service == t3code.ID {
			return errDenied
		}
		timer := c.Metrics.Provider(t.Service, true)
		remote, err := c.connect(ctx, t)
		if err != nil {
			timer.Finish(gatewayOutcome(ctx, err))
			return err
		}
		defer remote.Close()
		if len(remote.Tools) == 0 {
			timer.Finish("unavailable")
			return mcpclient.ErrUnavailable
		}
		timer.Finish("ok")
		saved, err := settings.Read[policy](c.policyDir(), "permissions-"+t.ID)
		if err != nil {
			return err
		}
		var tools []rule
		for _, tool := range remote.Tools {
			tool.Read = t.read(tool)
			mode := t.startingMode(tool, p, saved)
			locked := t.restriction(tool)
			if locked != "" {
				mode = "blocked"
			}
			tools = append(tools, rule{Tool: tool, Mode: mode, Locked: locked})
		}
		p.Tools = tools
		if p.Poll && !slices.ContainsFunc(tools, func(r rule) bool { return r.Name == turn.PollTool(t.Service) && r.Mode == "allow" }) {
			p.Poll = false
			p.FastUntil = time.Time{}
		}
	case "save":
		if len(in.Modes) != len(p.Tools) || len(p.Tools) == 0 {
			return errDenied
		}
		for i, r := range p.Tools {
			mode := in.Modes[r.Name]
			if mode != "blocked" && (r.Locked != "" || t.restriction(r.Tool) != "") {
				return errDenied
			}
			if mode != "blocked" && mode != "ask" && (mode != "allow" || !r.Read || !t.read(r.Tool)) {
				return errDenied
			}
			p.Tools[i].Mode = mode
		}
		p.Automation = in.Automation
		p.Poll = in.Poll && p.Automation
		if in.Fast != nil && *in.Fast {
			if !p.Poll {
				return errDenied
			}
			p.FastUntil = time.Now().UTC().Add(time.Hour)
		} else if in.Fast != nil || !p.Poll {
			p.FastUntil = time.Time{}
		}
		if p.Poll && t.Service == "maps" && !t.savedRoute() {
			return errDenied
		}
		if p.Poll && !slices.ContainsFunc(p.Tools, func(r rule) bool { return r.Mode == "allow" && r.Name == turn.PollTool(t.Service) }) {
			return errDenied
		}
	default:
		return errDenied
	}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	now, current, err := c.lookup(t.ID)
	if err != nil || now.binding() != t.binding() || current.Rev != in.Rev {
		return settings.ErrConflict
	}
	if !p.Poll {
		p.Notes, p.NotesRev = "", ""
	}
	if in.Action == "save" {
		p.Notes, p.NotesRev = "", ""
		p.MeetEvents = false
		if in.MeetEvents && (!c.anyEvents() || in.Notes == "" || t.Service != "calendar") {
			return errDenied
		}
		if in.Notes != "" {
			source, dp, e := c.lookup(in.Notes)
			if e != nil || !p.Poll || t.Service != "calendar" || (source.Service != "drive" && source.Service != "meet") || dp.Rev == "" {
				return errDenied
			}
			tools := []string{"search_files", "read_file_content"}
			if source.Service == "meet" {
				tools = []string{"read_meet_transcript"}
			}
			for _, tool := range tools {
				if _, ok := permitted(source, dp, turn.ToolQuery{Tool: tool}, true); !ok {
					return errDenied
				}
			}
			if in.MeetEvents && source.Service != "meet" {
				return errDenied
			}
			p.MeetEvents = in.MeetEvents
			p.Notes, p.NotesRev = source.ID, dp.Rev
		}
	}
	if err := c.configureHook(t, &p, in); err != nil {
		return err
	}
	p.Rev = rand.Text()
	p.Binding = t.binding()
	if current.Poll && (!p.Poll || daily.Known(t.Service)) && c.Store != nil {
		if err := c.withdrawLocked(ctx, t.ID); err != nil {
			return err
		}
	}
	defer c.reviewChanged()
	if err := settings.Save(c.policyDir(), "permissions-"+t.ID, p); err != nil {
		return err
	}
	return c.syncPeople(ctx)
}

func (c *Service) gatewayRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == "GET" {
		statuses, err := c.Store.PollStatuses(r.Context())
		if err != nil {
			w.WriteHeader(503)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.prune()
		var accounts []account
		{
			targets, err := c.targets()
			if err != nil {
				w.WriteHeader(503)
				return
			}
			for _, t := range targets {
				p, err := c.policy(t)
				if err != nil {
					w.WriteHeader(503)
					return
				}
				if t.Service == "discord" {
					continue
				}
				for i := range p.Tools {
					p.Tools[i].Schema = nil
				}
				if p.Notes != "" {
					if _, drive, err := c.lookup(p.Notes); err != nil || drive.Rev != p.NotesRev {
						p.Notes = ""
					}
				}
				a := account{EventsAvailable: t.Service == "calendar" && c.anyEvents(), MeetEvents: p.MeetEvents, Fixed: daily.Known(t.Service) || googleService(t.Service) || t.Service == "slack" || t.Service == home.ID || t.Service == t3code.ID, Hook: p.Hook, Signed: p.SigningKey != "", Pending: c.challengesByHook[p.Hook].until.After(time.Now()), Notes: p.Notes, AccessIssue: c.accessIssues[t.binding()], ID: t.ID, Name: t.Name, Service: t.Service, Rev: p.Rev, Automation: p.Automation, Poll: p.Poll, Tools: p.Tools, FastUntil: p.FastUntil}
				if c.watchable(t, p) && c.loadWatches() == nil {
					a.Events = c.watches[t.ID].status()
				}
				if t.Service == "github" && hookAllowed(t, p) {
					a.Events = c.notifications[t.ID].status()
				}
				if st, ok := statuses[t.ID]; ok && p.Poll && st.Principal == "mcp:"+t.Entry.GrantID {
					a.Status = &st
				}
				if t.Service == home.ID {
					selection, err := c.homeSelection(t.Entry)
					if err != nil {
						w.WriteHeader(503)
						return
					}
					if a.AllDevices, a.Exceptions = selection.All, len(selection.Except); !a.AllDevices {
						a.Devices = new(len(selection.Devices))
					} else if client := c.homeClient(t.ID); client != nil {
						a.Review = client.NeedsReview()
					}
					switch client := c.homeClient(t.ID); {
					case c.homeStatus[t.ID] == "sign_in":
						a.AccessIssue = "sign_in"
					case c.homeStatus[t.ID] == "setup":
						a.Connection = "setup"
					case client != nil && client.Offline():
						a.Connection = "offline"
					}
				}
				if t.Service == t3code.ID {
					selection, err := c.codingSelection(t.Entry)
					if err != nil {
						w.WriteHeader(503)
						return
					}
					a.Projects = new(len(selection.Projects))
					if g := codingGrant(t.Entry); !g.Expires.IsZero() {
						a.Expires = &g.Expires
					}
				}
				accounts = append(accounts, a)
			}
		}
		_ = json.MarshalWrite(w, map[string]any{"accounts": accounts})
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var in gatewayEdit
	if r.Header.Get("Content-Type") != "application/json" || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 96<<10), &in, json.RejectUnknownMembers(true)) != nil || strings.TrimSpace(in.ID) == "" {
		w.WriteHeader(400)
		return
	}
	if in.Action == "verification" {
		c.showChallenge(w, in)
		return
	}
	if (in.Fast != nil || in.Webhook != nil || in.Secret != "") && in.Action != "save" {
		w.WriteHeader(400)
		return
	}
	ctx, stop := context.WithTimeout(r.Context(), 20*time.Second)
	defer stop()
	err := c.changePolicy(ctx, in)
	if errors.Is(err, settings.ErrConflict) {
		w.WriteHeader(409)
		return
	}
	if err != nil {
		if in.Action == "discover" {
			_, rateLimited := errors.AsType[turn.GatewayDelay](err)
			switch {
			case errors.Is(err, mcpclient.ErrSignIn):
				w.WriteHeader(http.StatusFailedDependency)
			case errors.Is(err, mcpclient.ErrAccessDenied):
				w.WriteHeader(http.StatusForbidden)
			case rateLimited:
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				w.WriteHeader(http.StatusBadGateway)
			}
			return
		}
		w.WriteHeader(422)
		return
	}
	_ = json.MarshalWrite(w, map[string]string{"state": "saved"})
}

// Expose only a workflow-specific change token to paired clients.
func workflowVersion(t target, p policy) string {
	return digest("workflow/" + t.binding() + "/" + p.Rev)
}

// LinkedApps includes accounts even before polling is enabled.
func (c *Service) LinkedApps() (*integration.AppCatalog, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	if err != nil {
		return nil, err
	}
	catalog := &integration.AppCatalog{Settings: true}
	if c.Providers["slack"] && len(c.providers().slack) > 0 {
		form := c.slackForm()
		catalog.Setups = append(catalog.Setups, integration.AppSetup{Service: "slack", Authorization: form.Authorization, Title: form.Name, Description: form.Description, Symbol: form.Symbol})
	}
	if c.Providers["discord"] {
		setup, err := c.discordSetup()
		if err != nil {
			return nil, err
		}
		if setup != nil {
			catalog.Setups = append(catalog.Setups, *setup)
		}
	}
	for _, t := range targets {
		p, err := c.policy(t)
		if err != nil {
			return nil, err
		}
		form := settings.Definition(t.Service)
		if form.Name == "" {
			form.Name = "Managed MCP"
		}
		if form.Symbol == "" {
			form.Symbol = "square.grid.2x2"
		}
		app := integration.LinkedApp{Title: form.Name, Symbol: form.Symbol, Warning: form.Warning, Events: t.Entry.Events, ID: t.ID, Service: t.Service, Label: t.Name, Tools: len(p.Tools), Poll: p.Poll, Issue: c.accessIssues[t.binding()]}
		if t.Service == "slack" && app.Events {
			_, ok := permitted(t, p, turn.ToolQuery{Tool: "slack_read_channel"}, true)
			own, _ := c.slackApp(t.Entry.Credentials["client"])
			app.Events = own.appToken != "" && ok
		}
		if t.Service == "discord" {
			app.Events = c.discordLinks[t.ID].prefs.Events
		}
		for _, r := range p.Tools {
			if r.Locked != "" || t.restriction(r.Tool) != "" {
				continue
			}
			if r.Mode == "allow" && r.Read && t.read(r.Tool) {
				app.Reads++
			}
			if r.Mode == "ask" {
				app.Review++
			}
			if r.Mode == "ask" || r.Mode == "allow" && r.Read && t.read(r.Tool) {
				app.Actions = append(app.Actions, r.Name)
				if !r.Read && r.Mode == "ask" {
					app.Writes = append(app.Writes, r.Name)
				}
				app.Revision = workflowVersion(t, p)
			}
		}
		catalog.Items = append(catalog.Items, app)
	}
	return catalog, nil
}

func gatewayOutcome(ctx context.Context, err error) string {
	if err == nil {
		return "ok"
	}
	if _, ok := errors.AsType[turn.GatewayDelay](err); ok {
		return "rate"
	}
	switch {
	case errors.Is(err, turn.OutOfTurn):
		return "order"
	case errors.Is(err, errGoogleLarge):
		return "large"
	case errors.Is(err, errGoogleArguments):
		return "arguments"
	case errors.Is(err, errDenied):
		return "policy"
	case errors.Is(err, mcpclient.ErrServiceDisabled):
		return "disabled"
	case errors.Is(err, mcpclient.ErrSignIn):
		return "sign_in"
	case errors.Is(err, mcpclient.ErrAccessDenied):
		return "denied"
	case errors.Is(err, errEventChanged):
		return "changed"
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded:
		return "timeout"
	case errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled:
		return "canceled"
	default:
		return "unavailable"
	}
}

// Preserve rate-limit deadlines and provider errors for adaptive polling.
func (c *Service) Gateway(ctx context.Context, scope turn.Scope, q turn.ToolQuery) (turn.ToolResult, error) {
	result, err := c.Invoke(ctx, scope, q)
	if err == nil {
		return c.show(ctx, scope, q, result), nil
	}
	switch kind := gatewayOutcome(ctx, err); kind {
	case "large", "arguments", "policy", "disabled", "sign_in", "denied", "timeout":
		return turn.ToolResult{}, turn.GatewayFailure(kind)
	default:
		return turn.ToolResult{}, err
	}
}
