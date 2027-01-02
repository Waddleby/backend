package gateway

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"
	"waddleby.local/waddleby/turn"
)

const (
	transcriptGenerated = "google.workspace.meet.transcript.v2.fileGenerated"
	workspaceBase       = "https://workspaceevents.googleapis.com/v1/"
	meetTarget          = "//meet.googleapis.com/"
)

var (
	spaceResource      = regexp.MustCompile(`^spaces/[a-zA-Z0-9_-]{1,256}$`)
	subscriptionName   = regexp.MustCompile(`^subscriptions/[a-zA-Z0-9_-]{1,256}$`)
	transcriptResource = regexp.MustCompile(`^(conferenceRecords/[a-zA-Z0-9_-]{1,256})/transcripts/[a-zA-Z0-9_-]{1,256}$`)
)

type meetQueue interface {
	MeetSpaces(context.Context, turn.ToolAccount) ([]string, error)
	MeetReady(context.Context, turn.ToolAccount, string, time.Time, time.Time) error
}

// googleEvents is where Google reports changes for the accounts of one app.
type googleEvents struct {
	topic, subscription string
	credentials         jwt.Config
}

func newGoogleEvents(topic, subscription, raw string) (*googleEvents, error) {
	var identity struct {
		Type  string `json:"type"`
		Email string `json:"client_email"`
		Key   string `json:"private_key"`
		KeyID string `json:"private_key_id"`
	}
	valid := regexp.MustCompile(`^projects/([a-zA-Z0-9-]+)/(topics|subscriptions)/[a-zA-Z][a-zA-Z0-9_.~-]{2,254}$`)
	a, b := valid.FindStringSubmatch(topic), valid.FindStringSubmatch(subscription)
	if a == nil || b == nil || a[1] != b[1] || a[2] != "topics" || b[2] != "subscriptions" || json.Unmarshal([]byte(raw), &identity) != nil || identity.Type != "service_account" || identity.Email == "" || identity.Key == "" {
		return nil, errors.New("configure the dedicated Meet Pub/Sub topic, pull subscription and subscriber secret")
	}
	// Pin the issuer endpoint. The subscriber can only consume Pub/Sub. Each
	// Workspace subscription and every Meet read uses the chosen user's grant.
	return &googleEvents{topic, subscription, jwt.Config{Email: identity.Email, PrivateKey: []byte(identity.Key), PrivateKeyID: identity.KeyID, TokenURL: "https://oauth2.googleapis.com/token", Scopes: []string{"https://www.googleapis.com/auth/pubsub"}}}, nil
}

// Caller holds c.mu. A changed revision, revoked account, or disabled event
// switch invalidates both cached watches and in-flight event deliveries.
func (c *Service) meetGrant(id string) (turn.ToolAccount, target, bool) {
	cal, p, err := c.lookup(id)
	if err != nil || cal.Service != "calendar" || !p.MeetEvents || !p.Poll || p.Notes == "" {
		return turn.ToolAccount{}, target{}, false
	}
	mt, mp, err := c.lookup(p.Notes)
	_, calendarOK := permitted(cal, p, turn.ToolQuery{Tool: "list_events"}, true)
	_, readOK := permitted(mt, mp, turn.ToolQuery{Tool: "read_meet_transcript"}, true)
	if err != nil || mt.Service != "meet" || c.eventsFor(mt) == nil || !calendarOK || !readOK || mp.Rev != p.NotesRev {
		return turn.ToolAccount{}, target{}, false
	}
	return turn.ToolAccount{ID: id, Service: "calendar", Principal: cal.Entry.GrantID, Revision: p.Rev, Notes: p.Notes, NotesRev: p.NotesRev, Poll: true}, mt, true
}

func (c *Service) eventGrants(app GoogleApp) ([]turn.ToolAccount, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	targets, err := c.targets()
	if err != nil {
		return nil, err
	}
	var grants []turn.ToolAccount
	for _, t := range targets {
		if t.Service != "calendar" {
			continue
		}
		if a, mt, ok := c.meetGrant(t.ID); ok && c.linkedApp(mt.Entry) == app.ClientID {
			grants = append(grants, a)
		}
	}
	return grants, nil
}

func (c *Service) meetReader(ctx context.Context, a turn.ToolAccount) (googleReader, error) {
	c.mu.Lock()
	now, t, ok := c.meetGrant(a.ID)
	c.mu.Unlock()
	if !ok || now.Revision != a.Revision || now.Notes != a.Notes || now.NotesRev != a.NotesRev || now.Principal != a.Principal {
		return googleReader{}, errDenied
	}
	token, err := c.accountToken(ctx, t)
	return googleReader{token: token, current: func() bool {
		if ctx.Err() != nil {
			return false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		latest, _, ok := c.meetGrant(a.ID)
		return ok && latest.Revision == a.Revision && latest.Principal == a.Principal && latest.Notes == a.Notes && latest.NotesRev == a.NotesRev
	}}, err
}

type workspaceSub struct {
	Name     string   `json:"name"`
	Target   string   `json:"targetResource"`
	Events   []string `json:"eventTypes"`
	Endpoint struct {
		Topic string `json:"pubsubTopic"`
	} `json:"notificationEndpoint"`
	Expires time.Time `json:"expireTime"`
	State   string    `json:"state"`
}

type meetWatch struct {
	grant       turn.ToolAccount
	code, space string
}

func subscriptions(ctx context.Context, g googleReader, topic string) (map[string]workspaceSub, error) {
	params := url.Values{"filter": {`event_types:"` + transcriptGenerated + `"`}, "pageSize": {"100"}}
	bySpace := map[string]workspaceSub{}
	for range 10 {
		var page struct {
			Subs []workspaceSub `json:"subscriptions"`
			Next string         `json:"nextPageToken"`
		}
		if err := g.read(ctx, workspaceBase+"subscriptions", params, &page); err != nil {
			return nil, err
		}
		for _, sub := range page.Subs {
			if sub.Endpoint.Topic == topic && len(sub.Events) == 1 && sub.Events[0] == transcriptGenerated && subscriptionName.MatchString(sub.Name) {
				bySpace[sub.Target] = sub
			}
		}
		if page.Next == "" {
			return bySpace, nil
		}
		params.Set("pageToken", page.Next)
	}
	return nil, errGoogleLarge
}

// Recover subscriptions from Google on every reconciliation. Never retry a
// timed-out mutation inline. Re-list before deciding whether to renew or create.
func ensureSubscription(ctx context.Context, g googleReader, topic, space string, known map[string]workspaceSub, now time.Time) (workspaceSub, error) {
	target := meetTarget + space
	sub, found := known[target]
	if found && !subscriptionName.MatchString(sub.Name) {
		return workspaceSub{}, errDenied
	}
	if found && sub.State == "ACTIVE" && sub.Expires.After(now.Add(2*time.Hour)) {
		return sub, nil
	}
	method, path := "POST", "subscriptions"
	var query url.Values
	var payload any = map[string]any{"targetResource": target, "eventTypes": []string{transcriptGenerated}, "notificationEndpoint": map[string]string{"pubsubTopic": topic}, "ttl": "86400s"}
	if found {
		if sub.State == "SUSPENDED" {
			method, path = "POST", sub.Name+":reactivate"
			payload = struct{}{}
		} else {
			method, path = "PATCH", sub.Name
			query = url.Values{"updateMask": {"ttl"}}
			payload = map[string]string{"ttl": "86400s", "name": sub.Name}
		}
	}
	data, err := g.request(ctx, method, workspaceBase+path, query, payload)
	if err != nil {
		return workspaceSub{}, err
	}
	var op struct {
		Done     bool         `json:"done"`
		Response workspaceSub `json:"response"`
	}
	if json.Unmarshal(data, &op) != nil {
		return workspaceSub{}, errDenied
	}
	if !op.Done {
		return sub, nil
	}
	s := op.Response
	if s.Target != target || s.Endpoint.Topic != topic || !subscriptionName.MatchString(s.Name) || !slices.Equal(s.Events, []string{transcriptGenerated}) || s.State != "ACTIVE" {
		return workspaceSub{}, errDenied
	}
	return s, nil
}

func (c *Service) syncWatches(ctx context.Context, events *googleEvents, grants []turn.ToolAccount) (map[string][]meetWatch, bool) {
	queue, ok := c.Store.(meetQueue)
	if !ok {
		return nil, false
	}
	watches := map[string][]meetWatch{}
	complete := true
	for _, a := range grants {
		codes, err := queue.MeetSpaces(ctx, a)
		if err != nil {
			complete = false
			continue
		}
		if len(codes) == 0 {
			continue
		}
		g, err := c.meetReader(ctx, a)
		if err != nil {
			complete = false
			continue
		}
		known, err := subscriptions(ctx, g, events.topic)
		if err != nil {
			complete = false
			continue
		}
		for _, code := range codes[:min(50, len(codes))] {
			if !meetCode.MatchString(code) {
				continue
			}
			var space struct {
				Name string `json:"name"`
				Code string `json:"meetingCode"`
			}
			if g.read(ctx, meetBase+"spaces/"+code, url.Values{"fields": {"name,meetingCode"}}, &space) != nil || !spaceResource.MatchString(space.Name) || space.Code != code {
				complete = false
				continue
			}
			sub, err := ensureSubscription(ctx, g, events.topic, space.Name, known, time.Now())
			if err != nil {
				complete = false
				continue
			}
			if sub.Name != "" && sub.State == "ACTIVE" {
				known[sub.Target] = sub
				watches[sub.Name] = append(watches[sub.Name], meetWatch{a, code, space.Name})
			}
		}
	}
	return watches, complete
}

type meetMessage struct {
	Ack     string `json:"ackId"`
	Message struct {
		Attr map[string]string `json:"attributes"`
		Data []byte            `json:"data"`
	} `json:"message"`
}

func (c *Service) receiveMeet(ctx context.Context, item meetMessage, watches map[string][]meetWatch) error {
	attrs := item.Message.Attr
	source, ok := strings.CutPrefix(attrs["ce-source"], "//workspaceevents.googleapis.com/")
	if !ok || attrs["ce-type"] != transcriptGenerated || !subscriptionName.MatchString(source) || len(item.Message.Data) > 8192 {
		return nil
	}
	var data struct {
		Transcript struct {
			Name string `json:"name"`
		} `json:"transcript"`
	}
	if json.Unmarshal(item.Message.Data, &data) != nil {
		return nil
	}
	parts := transcriptResource.FindStringSubmatch(data.Transcript.Name)
	if parts == nil {
		return nil
	}
	for _, watch := range watches[source] {
		if attrs["ce-subject"] != meetTarget+watch.space {
			continue
		}
		g, err := c.meetReader(ctx, watch.grant)
		if errors.Is(err, errDenied) {
			continue
		}
		if err != nil {
			return err
		}
		// Pub/Sub is a hint only. Confirm the occurrence, time window and finished
		// artifact directly with Google, without reading the transcript here.
		var rec struct {
			Name  string    `json:"name"`
			Space string    `json:"space"`
			Start time.Time `json:"startTime"`
			End   time.Time `json:"endTime"`
		}
		if err = g.read(ctx, meetBase+parts[1], url.Values{"fields": {"name,space,startTime,endTime"}}, &rec); err != nil {
			return err
		}
		if rec.Name != parts[1] || rec.Space != watch.space || rec.Start.IsZero() {
			continue
		}
		if rec.End.IsZero() {
			return errPendingMeet
		}
		var artifact struct {
			Name  string `json:"name"`
			State string `json:"state"`
		}
		if err = g.read(ctx, meetBase+data.Transcript.Name, url.Values{"fields": {"name,state"}}, &artifact); err != nil {
			return err
		}
		if artifact.Name != data.Transcript.Name || artifact.State != "FILE_GENERATED" {
			return errPendingMeet
		}
		if queue, ok := c.Store.(meetQueue); ok && g.current() {
			if err = queue.MeetReady(ctx, watch.grant, watch.code, rec.Start, rec.End); err != nil {
				return err
			}
		}
	}
	return nil
}

var errPendingMeet = errors.New("waiting for a completed Meet transcript")

func pubsubCall(ctx context.Context, client *http.Client, subscription, action string, payload, output any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://pubsub.googleapis.com/v1/"+subscription+":"+action, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return errDenied
	}
	if output == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, output)
}

func (c *Service) pullMeet(ctx context.Context, client *http.Client, subscription string, watches map[string][]meetWatch) error {
	var batch struct {
		Received []meetMessage `json:"receivedMessages"`
	}
	if err := pubsubCall(ctx, client, subscription, "pull", map[string]int{"maxMessages": 8}, &batch); err != nil {
		return err
	}
	var ack []string
	var failed error
	for _, item := range batch.Received {
		if item.Ack == "" {
			continue
		}
		receive := func() error { return c.receiveMeet(ctx, item, watches) }
		// Meet messages name their event type. Gmail messages have no attributes.
		if item.Message.Attr["ce-type"] == "" {
			receive = func() error { return c.receiveMail(ctx, item) }
		}
		if err := receive(); err != nil {
			failed = err
			continue
		}
		ack = append(ack, item.Ack)
	}
	if len(ack) > 0 {
		if err := pubsubCall(ctx, client, subscription, "acknowledge", map[string]any{"ackIds": ack}, nil); err != nil {
			return err
		}
	}
	return failed
}

// ServeMeetEvents listens to the topic of every app that has one.
func (c *Service) ServeMeetEvents(ctx context.Context) error {
	return c.withProviders(ctx, func(ctx context.Context) {
		var apps sync.WaitGroup
		for _, app := range c.providers().google {
			if app.events != nil {
				apps.Go(func() { c.serveEvents(ctx, app) })
			}
		}
		apps.Wait()
	})
}

func (c *Service) serveEvents(ctx context.Context, app GoogleApp) {
	tokens := app.events.credentials.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, noRedirect))
	client := &http.Client{Transport: &oauth2.Transport{Source: tokens}, Timeout: 40 * time.Second, CheckRedirect: noRedirect.CheckRedirect}
	var watches map[string][]meetWatch
	var refresh time.Time
	var warned bool
	for ctx.Err() == nil {
		wait := time.Second
		if time.Now().After(refresh) {
			grants, err := c.eventGrants(app)
			if err != nil {
				watches = nil
			} else {
				scan, cancel := context.WithTimeout(ctx, 45*time.Second)
				var complete bool
				watches, complete = c.syncWatches(scan, app.events, grants)
				cancel()
				if !complete && !warned {
					slog.Warn("Meet subscription check incomplete, scheduled recaps remain active")
				}
				warned = !complete
			}
			refresh = time.Now().Add(2 * time.Minute)
		}
		if len(watches) == 0 && !c.mailWatched(app) {
			wait = 30 * time.Second
		} else if err := c.pullMeet(ctx, client, app.events.subscription, watches); err != nil {
			if ctx.Err() == nil && !errors.Is(err, errPendingMeet) {
				c.Metrics.Warn("meet", err)
			}
			wait = 15 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
