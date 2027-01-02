package gateway

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/oauth2"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
)

// GoogleApp is one OAuth client of the owner. An app in Google's Personal mode
// only lets the account in that created it, so each account may need its own.
type GoogleApp struct {
	Name    string // What the owner calls it.
	Project string // The ID of its Google Cloud project, if the export has one.
	oauth2.Config
	events *googleEvents
}

const maxGoogleApps = 16

// GoogleExport reads the web clients downloaded from Google: one, several in a
// list, or several files one after another.
func GoogleExport(raw, redirect string) ([]GoogleApp, error) {
	type export struct {
		Web struct {
			ID        string   `json:"client_id"`
			Project   string   `json:"project_id"`
			Secret    string   `json:"client_secret"`
			Redirects []string `json:"redirect_uris"`
		} `json:"web"`
	}
	parts, err := splitExports(raw)
	if err != nil {
		return nil, err
	}
	var files []export
	for _, part := range parts {
		var one export
		if json.Unmarshal([]byte(part), &one) != nil {
			return nil, errors.New("the Google web client file is not an export from Google")
		}
		files = append(files, one)
	}
	if len(files) == 0 || len(files) > maxGoogleApps {
		return nil, fmt.Errorf("the Google web client file needs 1 to %d clients", maxGoogleApps)
	}
	var apps []GoogleApp
	for _, f := range files {
		if !slices.Contains(f.Web.Redirects, redirect) {
			return nil, fmt.Errorf("register the exact Google callback in project %q and download its updated web client JSON", f.Web.Project)
		}
		cfg, err := googleClient(f.Web.ID, f.Web.Secret, redirect)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(apps, func(a GoogleApp) bool { return a.ClientID == cfg.ClientID }) {
			return nil, fmt.Errorf("the client of project %q is listed twice", f.Web.Project)
		}
		apps = append(apps, GoogleApp{Name: f.Web.Project, Project: f.Web.Project, Config: *cfg})
	}
	return apps, nil
}

// splitExports separates several files in a row or in a list.
func splitExports(raw string) ([]string, error) {
	var parts []string
	for dec := jsontext.NewDecoder(strings.NewReader(raw)); ; {
		value, err := dec.ReadValue()
		if errors.Is(err, io.EOF) {
			return parts, nil
		}
		if err != nil {
			return nil, errors.New("the Google web client file is not valid JSON")
		}
		if value.Kind() != '[' {
			parts = append(parts, string(value))
			continue
		}
		var list []jsontext.Value
		if err := json.Unmarshal(value, &list); err != nil {
			return nil, err
		}
		for _, v := range list {
			parts = append(parts, string(v))
		}
	}
}

func (c *Service) googleApp(client string) (GoogleApp, bool) {
	i := slices.IndexFunc(c.providers().google, func(a GoogleApp) bool { return a.ClientID == client })
	if i < 0 {
		return GoogleApp{}, false
	}
	return c.providers().google[i], true
}

// chosenApp is the one picked in the form. A form with one app offers no choice.
func (c *Service) chosenApp(client string) GoogleApp {
	if app, ok := c.googleApp(client); ok {
		return app
	}
	return c.providers().google[0]
}

// linkedApp names the client that an account signed in with. Without a grant, or
// if its client is gone, a new sign-in starts with the first one.
func (c *Service) linkedApp(e settings.Entry) string {
	var g grant
	_ = json.Unmarshal([]byte(e.Token), &g)
	return c.chosenApp(g.Client).ClientID
}

// googleForm lets the owner choose the app, if there are several.
func (c *Service) googleForm(service string) connector.Form {
	form := settings.Definition(service)
	if len(c.providers().google) < 2 || !googleService(service) {
		return form
	}
	field := connector.Field{Key: "app", Type: "select", Label: "Google app", Required: true,
		Hint: "In Personal mode, choose the one that this Google account created."}
	for _, app := range c.providers().google {
		field.Options = append(field.Options, connector.Option{Value: app.ClientID, Label: cmp.Or(app.Name, app.Project, app.ClientID)})
	}
	form.Fields = slices.Insert(slices.Clone(form.Fields), 1, field)
	return form
}

// eventsFor returns the topic of the account's own app. Google accepts no topic
// of another project. Regular checks go on without one.
func (c *Service) eventsFor(t target) *googleEvents {
	app, _ := c.googleApp(c.linkedApp(t.Entry))
	return app.events
}
