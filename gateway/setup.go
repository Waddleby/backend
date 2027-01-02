package gateway

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/applekey"
	"waddleby.local/waddleby/bus"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/connector/daily"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/setup"
	"waddleby.local/waddleby/triage"
)

// providerApps holds what the owner set up at providers. A change replaces the
// whole snapshot, so a request never sees half of it.
type providerApps struct {
	mu      sync.Mutex
	set     *providerSet
	changed chan struct{}
	files   *setup.Files
	// unmounted names kinds of accounts without a volume.
	unmounted []string
	// screening is the last problem of the quick check in the log.
	screening triage.Problem
}

type providerSet struct {
	google []GoogleApp
	slack  []slackApp
	apple  *daily.Apple
	decide triage.Decide
}

func (c *Service) providers() *providerSet {
	c.apps.mu.Lock()
	defer c.apps.mu.Unlock()
	if c.apps.set == nil {
		return &providerSet{}
	}
	return c.apps.set
}

func (c *Service) useProviders(next *providerSet) {
	c.apps.mu.Lock()
	defer c.apps.mu.Unlock()
	c.apps.set = next
	if c.apps.changed != nil {
		close(c.apps.changed)
	}
	c.apps.changed = make(chan struct{})
}

// withProviders runs work that depends on the apps, and starts it again after
// the owner changed one.
func (c *Service) withProviders(ctx context.Context, run func(context.Context)) error {
	for ctx.Err() == nil {
		c.apps.mu.Lock()
		if c.apps.changed == nil {
			c.apps.changed = make(chan struct{})
		}
		changed := c.apps.changed
		c.apps.mu.Unlock()
		session, stop := context.WithCancel(ctx)
		var work sync.WaitGroup
		work.Go(func() { run(session) })
		select {
		case <-ctx.Done():
		case <-changed:
		}
		stop()
		work.Wait()
	}
	return nil
}

func (c *Service) anyEvents() bool {
	return slices.ContainsFunc(c.providers().google, func(a GoogleApp) bool { return a.events != nil })
}

// appOf names the app that an account signed in with.
func (c *Service) appOf(service string, e settings.Entry) string {
	if service == "slack" {
		return e.Credentials["client"]
	}
	return c.linkedApp(e)
}

func googleCallback(origin string) string { return origin + callbackPath }
func slackCallback(origin string) string  { return origin + callbackFor("slack") }

// readGoogle turns one entry into an app. Its topic and subscription follow
// Google's project unless the owner named others.
func readGoogle(e settings.Entry, origin string) (GoogleApp, error) {
	apps, err := GoogleExport(setup.Text(e, "client"), googleCallback(origin))
	if err != nil {
		return GoogleApp{}, setup.Problem("This isn’t a web client from Google with the callback " + googleCallback(origin) + ". Register that address and download the file again.")
	}
	if len(apps) != 1 {
		return GoogleApp{}, setup.Problem("Add one file for each app.")
	}
	app := apps[0]
	app.Name = e.Name
	if key := setup.Text(e, "eventsKey"); key != "" {
		topic := cmp.Or(setup.Text(e, "topic"), "projects/"+app.Project+"/topics/waddleby-meet")
		subscription := cmp.Or(setup.Text(e, "subscription"), "projects/"+app.Project+"/subscriptions/waddleby-meet-pull")
		if app.events, err = newGoogleEvents(topic, subscription, key); err != nil {
			return app, setup.Problem("Instant updates need the key file of a service account, and a topic and subscription such as projects/my-project/topics/waddleby-meet.")
		}
		if project, _, _ := strings.Cut(strings.TrimPrefix(topic, "projects/"), "/"); app.Project != "" && project != app.Project && !digits(project) {
			return app, setup.Problem("The topic has to be in the app’s own project, " + app.Project + ".")
		}
	}
	return app, nil
}

// digits tells a project number, which can't be compared with an ID.
func digits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// slackClientID tells the client ID from the secrets beside it at Slack.
var slackClientID = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

func readSlack(e settings.Entry, origin string) (slackApp, error) {
	app, err := newSlackApp(e.Name, setup.Text(e, "clientId"), setup.Text(e, "clientSecret"), setup.Text(e, "appToken"), slackCallback(origin))
	if err != nil {
		return app, setup.Problem("Check the client ID and secret. The token for live messages starts with xapp-.")
	}
	return app, nil
}

func readApple(e settings.Entry) (*daily.Apple, error) {
	key, err := applekey.Parse(setup.Text(e, "team"), setup.Text(e, "keyId"), setup.Text(e, "key"))
	if err != nil || setup.Text(e, "service") == "" {
		return nil, setup.Problem("Check the team ID, the key ID, the key file and the WeatherKit service.")
	}
	return &daily.Apple{Key: key, Service: setup.Text(e, "service")}, nil
}

const (
	screeningOpenAI = "openai"
	screeningTitle  = "Quick check of updates"
)

func readScreening(e settings.Entry) (triage.Decide, error) {
	model, key := setup.Text(e, "model"), setup.Text(e, "key")
	if setup.Text(e, "provider") == screeningOpenAI {
		if key == "" {
			return nil, setup.Problem("OpenAI needs an API key.")
		}
		// A new address asks for its key again. So a saved key of somebody else
		// never goes to OpenAI.
		if setup.Text(e, "url") != "" {
			return nil, setup.Problem("OpenAI Decisions has no address of its own. Reload the page and enter the key from OpenAI.")
		}
		return triage.OpenAI(key, cmp.Or(model, triage.DefaultDecisionModel)), nil
	}
	temperature, _ := e.Values["temperature"].(float64)
	decide, err := triage.Model(setup.Text(e, "url"), model, key, temperature)
	if p, ok := errors.AsType[triage.Problem](err); ok {
		return nil, setup.Problem(upper(p.Error()) + ".")
	}
	if err != nil {
		return nil, setup.Problem("Enter the address of the provider’s API, such as https://openrouter.ai/api/v1, and the name of a model.")
	}
	return decide, nil
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// PrepareSetup loads the apps and takes over settings from before the page.
func (c *Service) PrepareSetup(secret func(string) (string, error)) error {
	for _, dir := range []string{"google", "mcp", "homeassistant", "github", "linear", "notion", "slack", "discord", "t3code"} {
		err := os.MkdirAll(filepath.Join(c.Root, dir), 0700)
		if err != nil && dir == "mcp" {
			return err
		}
		if err != nil {
			// A Compose file from before has volumes only for the apps chosen then.
			// The others can't keep an account, so the owner doesn't see them.
			slog.Warn("no volume for these accounts, update the Compose file to use them", "service", dir)
			c.apps.unmounted = append(c.apps.unmounted, dir)
			delete(c.Providers, dir)
		}
	}
	forms := slices.DeleteFunc(c.setupForms(), func(f setup.Form) bool { return slices.Contains(c.apps.unmounted, f.ID) })
	c.apps.files = &setup.Files{Dir: c.policyDir(), Forms: forms, Changed: func() {
		if c.loadProviders() == nil {
			c.reviewChanged()
		}
	}}
	if err := c.importSetup(secret); err != nil {
		return err
	}
	return c.loadProviders()
}

func (c *Service) loadProviders() error {
	next := &providerSet{}
	for _, id := range []string{"google", "slack", "apple", "screening"} {
		entries, err := c.apps.files.Entries(id)
		if err != nil {
			return err
		}
		if slices.Contains(c.apps.unmounted, id) {
			continue
		}
		for _, e := range entries {
			// A saved entry was checked. If the address of the server changed since,
			// only this app is missing, and the page says why.
			switch id {
			case "google":
				if app, err := readGoogle(e, c.Origin); err == nil {
					next.google = append(next.google, app)
				}
			case "slack":
				if app, err := readSlack(e, c.Origin); err == nil {
					next.slack = append(next.slack, app)
				}
			case "apple":
				next.apple, _ = readApple(e)
			case "screening":
				next.decide, _ = readScreening(e)
			}
		}
	}
	c.useProviders(next)
	return nil
}

func (c *Service) setupForms() []setup.Form {
	other := &connector.Only{Key: "provider", Value: "compatible"}
	private := connector.Field{Key: "allowHTTP", Type: "toggle", Label: "Allow plain HTTP on a private network", Advanced: true, Only: other}
	return []setup.Form{
		{ID: "google", Section: "apps", Title: "Google apps", Several: true, Address: googleCallback(c.Origin), Guide: "google",
			Description: "For Gmail, Calendar, Drive and the other Google services. In Personal mode, create one app with each Google account.",
			Fields: []connector.Field{
				{Key: "client", Type: "file", Label: "Client file", Required: true, Hint: "The JSON file that Google offers after you create a web client."},
				{Key: "eventsKey", Type: "file", Label: "Key for instant updates", Advanced: true, Hint: "Optional. The key file of the service account that reads the Pub/Sub subscription. Without it, Pip checks for changes every few minutes."},
				{Key: "topic", Type: "text", Label: "Pub/Sub topic", Advanced: true, Placeholder: "projects/my-project/topics/waddleby-meet"},
				{Key: "subscription", Type: "text", Label: "Pub/Sub subscription", Advanced: true, Placeholder: "projects/my-project/subscriptions/waddleby-meet-pull"},
			},
			Check: func(e settings.Entry) error {
				app, err := readGoogle(e, c.Origin)
				if err != nil {
					return err
				}
				return c.unique("google", e, func(o settings.Entry) bool {
					other, err := readGoogle(o, c.Origin)
					return err == nil && other.ClientID == app.ClientID
				})
			},
			Note: func(e settings.Entry) string {
				app, err := readGoogle(e, c.Origin)
				if p, ok := errors.AsType[setup.Problem](err); ok {
					return string(p)
				}
				if app.events != nil {
					return app.Project + " · instant updates"
				}
				return app.Project
			}},
		{ID: "slack", Section: "apps", Title: "Slack apps", Several: true, Address: slackCallback(c.Origin), Guide: "slack",
			Description: "One app works for one workspace. Add another app for each further workspace.",
			Fields: []connector.Field{
				{Key: "clientId", Type: "text", Label: "Client ID", Required: true, Placeholder: "1234567890123.9876543210987", Hint: "Two numbers with a dot, under Basic Information → App Credentials."},
				{Key: "clientSecret", Type: "secret", Label: "Client secret", Required: true, Hint: "Not the signing secret, which is on the same page."},
				{Key: "appToken", Type: "secret", Label: "App-level token", Placeholder: "xapp-…", Hint: "Optional. With it, Pip notices messages right away."},
			},
			Check: func(e settings.Entry) error {
				if !slackClientID.MatchString(setup.Text(e, "clientId")) {
					return setup.Problem("This isn’t the client ID. It has two numbers with a dot, such as 1234567890123.9876543210987.")
				}
				if _, err := readSlack(e, c.Origin); err != nil {
					return err
				}
				return c.unique("slack", e, func(o settings.Entry) bool { return setup.Text(o, "clientId") == setup.Text(e, "clientId") })
			}},
		{ID: "apple", Section: "apps", Title: "Apple Weather and Maps", Guide: "places",
			Description: "For forecasts, routes and place search with your own Apple developer account.",
			Fields: []connector.Field{
				{Key: "team", Type: "text", Label: "Team ID", Required: true}, {Key: "keyId", Type: "text", Label: "Key ID", Required: true},
				{Key: "key", Type: "file", Label: "Key file", Required: true, Hint: "The .p8 file with WeatherKit and Maps turned on."},
				{Key: "service", Type: "text", Label: "WeatherKit service ID", Required: true, Placeholder: "com.example.weather"},
			},
			Check: func(e settings.Entry) error { _, err := readApple(e); return err }},
		{ID: "screening", Section: "models", Title: screeningTitle, Guide: "settings-guide",
			Description: "A small model can look at routine updates before Pip does. Choose below what happens with its votes. Updates go to this provider, and it may bill you.",
			Fields: []connector.Field{
				{Key: "provider", Type: "select", Label: "Provider", Required: true, Options: []connector.Option{{Value: screeningOpenAI, Label: "OpenAI Decisions (recommended)"}, {Value: "compatible", Label: "Another provider or your own server"}}},
				{Key: "url", Type: "url", Label: "API address", Placeholder: "https://openrouter.ai/api/v1", Hint: "Has to offer chat completions like OpenAI.", Only: other},
				{Key: "key", Type: "secret", Label: "API key", Hint: "Only your own server may work without one."},
				{Key: "model", Type: "text", Label: "Model", Hint: "Leave it empty with OpenAI Decisions to use " + triage.DefaultDecisionModel + "."},
				{Key: "temperature", Type: "number", Label: "Temperature", Advanced: true, Only: other}, private,
			},
			Check: func(e settings.Entry) error { _, err := readScreening(e); return err },
			Try: func(ctx context.Context, e settings.Entry) (string, error) {
				decide, err := readScreening(e)
				if err != nil {
					return "", err
				}
				ctx, stop := context.WithTimeout(ctx, triage.Timeout)
				defer stop()
				started := time.Now()
				_, err = decide(ctx, triage.Batch{Time: time.Now().Format(time.RFC3339), Items: []triage.Item{{Source: "github", Resource: "notification:1", Text: "acme/site#7 · Fix a typo"}, {Source: "github", Resource: "notification:2", Text: "acme/site#8 · The shop is down"}}})
				if p, ok := errors.AsType[triage.Problem](err); ok {
					return "", setup.Problem(upper(p.Error()) + ".")
				}
				if err != nil {
					return "", setup.Problem("No valid answer. Check the address, the key and the model.")
				}
				return "It works. The answer took " + time.Since(started).Round(100*time.Millisecond).String() + ".", nil
			}},
	}
}

func (c *Service) unique(id string, e settings.Entry, same func(settings.Entry) bool) error {
	entries, err := c.apps.files.Entries(id)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(entries, func(o settings.Entry) bool { return o.ID != e.ID && same(o) }) {
		return setup.Problem("This app is already in the list.")
	}
	return nil
}

func (c *Service) importSetup(secret func(string) (string, error)) error {
	read := func(name string) (string, error) {
		raw, err := secret(name)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return raw, err
	}
	raw, err := read("google_oauth")
	if err != nil {
		return err
	}
	var google []settings.Entry
	if raw != "" {
		exports, err := splitExports(raw)
		if err != nil {
			return err
		}
		key, err := read("google_pubsub")
		if err != nil {
			return err
		}
		topic, subscription := setup.Lookup("WADDLEBY_MEET_EVENTS_TOPIC"), setup.Lookup("WADDLEBY_MEET_EVENTS_SUBSCRIPTION")
		for i, one := range exports {
			apps, err := GoogleExport(one, googleCallback(c.Origin))
			if err != nil {
				return err
			}
			e := setup.Imported(cmp.Or(apps[0].Project, "Google"), settings.Values{}, map[string]string{"client": one})
			// The single topic of before belongs to the app in its project.
			if key != "" && topic != "" && (len(exports) == 1 || strings.HasPrefix(topic, "projects/"+apps[0].Project+"/")) {
				e.Values["topic"], e.Values["subscription"], e.Credentials["eventsKey"] = topic, subscription, key
			}
			if i > 0 && slices.ContainsFunc(google, func(o settings.Entry) bool { return o.Name == e.Name }) {
				e.Name += " " + string(rune('1'+i))
			}
			google = append(google, e)
		}
	}
	var slack, apple, screening []settings.Entry
	if id := setup.Lookup("WADDLEBY_SLACK_CLIENT_ID"); id != "" {
		slack = append(slack, setup.Imported("Slack", settings.Values{"clientId": id}, map[string]string{"clientSecret": setup.Lookup("WADDLEBY_SLACK_CLIENT_SECRET"), "appToken": setup.Lookup("WADDLEBY_SLACK_APP_TOKEN")}))
	}
	if team := setup.Lookup("WADDLEBY_APPLE_TEAM"); team != "" && setup.Lookup("WADDLEBY_APPLE_WEATHER_SERVICE") != "" {
		key, err := read("apple_maps_key")
		if err != nil {
			return err
		}
		apple = append(apple, setup.Imported("Apple Weather and Maps", settings.Values{"team": team, "keyId": setup.Lookup("WADDLEBY_APPLE_KEY_ID"), "service": setup.Lookup("WADDLEBY_APPLE_WEATHER_SERVICE")}, map[string]string{"key": key}))
	}
	// Any setting of a chosen endpoint rules out OpenAI Decisions, so an
	// incomplete configuration cannot send updates there.
	url, model, key := setup.Lookup("WADDLEBY_TRIAGE_ENDPOINT"), setup.Lookup("WADDLEBY_TRIAGE_MODEL"), setup.Lookup("WADDLEBY_TRIAGE_API_KEY")
	if url != "" && model != "" {
		temperature, _ := strconv.ParseFloat(setup.Lookup("WADDLEBY_TRIAGE_TEMPERATURE"), 64)
		screening = append(screening, setup.Imported(screeningTitle, settings.Values{"provider": "compatible", "url": url, "model": model, "temperature": temperature, "allowHTTP": strings.HasPrefix(url, "http:")}, map[string]string{"key": key}))
	} else if old := setup.Lookup("WADDLEBY_DECISIONS_API_KEY"); old != "" && url == "" && model == "" && key == "" {
		screening = append(screening, setup.Imported(screeningTitle, settings.Values{"provider": screeningOpenAI, "model": setup.Lookup("WADDLEBY_DECISIONS_MODEL")}, map[string]string{"key": old}))
	}
	for _, one := range []struct {
		id, from string
		entries  []settings.Entry
	}{
		{"google", "private/google_oauth.json, WADDLEBY_MEET_EVENTS_TOPIC, WADDLEBY_MEET_EVENTS_SUBSCRIPTION", google},
		{"slack", "WADDLEBY_SLACK_CLIENT_ID, WADDLEBY_SLACK_CLIENT_SECRET, WADDLEBY_SLACK_APP_TOKEN", slack},
		{"apple", "WADDLEBY_APPLE_TEAM, WADDLEBY_APPLE_KEY_ID, WADDLEBY_APPLE_WEATHER_SERVICE", apple},
		{"screening", "WADDLEBY_TRIAGE_ENDPOINT, WADDLEBY_TRIAGE_MODEL, WADDLEBY_TRIAGE_API_KEY, WADDLEBY_DECISIONS_API_KEY", screening},
	} {
		if err := c.apps.files.Import(one.id, strings.Split(one.from, ", "), one.entries...); err != nil {
			return err
		}
	}
	return nil
}

// Screen asks the provider for the quick check, if the owner chose one. The
// worker only learns that there was no answer and hands the updates to the agent,
// so the log says why, once until the reason changes.
func (c *Service) Screen(ctx context.Context, b triage.Batch) (triage.Result, error) {
	decide := c.providers().decide
	if decide == nil {
		return triage.Result{}, triage.Problem("no provider is set up for the quick check")
	}
	result, err := decide(ctx, b)
	problem, _ := errors.AsType[triage.Problem](err)
	if errors.Is(err, context.DeadlineExceeded) {
		problem = "the screening model takes too long to answer, try a faster one"
	}
	c.apps.mu.Lock()
	defer c.apps.mu.Unlock()
	if problem != "" && problem != c.apps.screening {
		slog.Warn("events go to the agent unscreened", "detail", string(problem))
	}
	if err == nil || problem != "" {
		c.apps.screening = problem
	}
	return result, err
}

// Setup reaches the settings that the gateway keeps.
func (c Client) Setup() setup.Source { return remoteSetup{c.Bus} }

type remoteSetup struct{ bus transport }

func (r remoteSetup) Groups(ctx context.Context) ([]setup.Group, error) {
	return rpc[[]setup.Group](ctx, r.bus, bus.Control, "setup", nil, 5*time.Second)
}

func (r remoteSetup) Change(ctx context.Context, in setup.Change) setup.Reply {
	out, err := rpc[setup.Reply](ctx, r.bus, bus.Control, "change-setup", in, 22*time.Second)
	if err != nil {
		return setup.Reply{Problem: "The service for connected apps doesn’t answer. Try again."}
	}
	return out
}
