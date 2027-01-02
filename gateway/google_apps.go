package gateway

import (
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
	Project string // The ID of its Google Cloud project, if the export has one.
	oauth2.Config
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
	var files []export
	for dec := jsontext.NewDecoder(strings.NewReader(raw)); ; {
		value, err := dec.ReadValue()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("the Google web client file is not valid JSON")
		}
		list := []export{{}}
		if value.Kind() == '[' {
			err = json.Unmarshal(value, &list)
		} else {
			err = json.Unmarshal(value, &list[0])
		}
		if err != nil {
			return nil, errors.New("the Google web client file is not an export from Google")
		}
		files = append(files, list...)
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
		apps = append(apps, GoogleApp{f.Web.Project, *cfg})
	}
	return apps, nil
}

func (c *Service) googleApp(client string) (GoogleApp, bool) {
	i := slices.IndexFunc(c.Google, func(a GoogleApp) bool { return a.ClientID == client })
	if i < 0 {
		return GoogleApp{}, false
	}
	return c.Google[i], true
}

// chosenApp is the one picked in the form. A form with one app offers no choice.
func (c *Service) chosenApp(client string) GoogleApp {
	if app, ok := c.googleApp(client); ok {
		return app
	}
	return c.Google[0]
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
	if len(c.Google) < 2 || !googleService(service) {
		return form
	}
	field := connector.Field{Key: "app", Type: "select", Label: "Google app", Required: true,
		Hint: "The Google Cloud project to sign in with. In Personal mode, choose the one this Google account created."}
	for _, app := range c.Google {
		label := app.Project
		if label == "" || slices.ContainsFunc(c.Google, func(a GoogleApp) bool { return a.Project == app.Project && a.ClientID != app.ClientID }) {
			short, _, _ := strings.Cut(app.ClientID, ".")
			label = strings.TrimSpace(label + " " + short[:min(20, len(short))])
		}
		field.Options = append(field.Options, connector.Option{Value: app.ClientID, Label: label})
	}
	form.Fields = slices.Insert(slices.Clone(form.Fields), 1, field)
	return form
}

// ownsTopic reports whether Google accepts the Pub/Sub topic for this account.
// It has to be in the project of the account's app. Regular checks go on without.
func (c *Service) ownsTopic(t target) bool {
	if c.events == nil {
		return false
	}
	project, _, _ := strings.Cut(strings.TrimPrefix(c.events.topic, "projects/"), "/")
	app, _ := c.googleApp(c.linkedApp(t.Entry))
	return app.Project == project || !slices.ContainsFunc(c.Google, func(a GoogleApp) bool { return a.Project == project })
}
