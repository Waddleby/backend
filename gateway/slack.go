package gateway

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/slack-go/slack"
	"golang.org/x/oauth2"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/settings"
)

// The exact same scope list is used for the import and the user grant.
//
//go:embed slack-manifest.json
var slackManifest []byte

// slackApp is one app of the owner. Each account belongs to the one it signed in with.
type slackApp struct {
	name     string
	client   oauth2.Config
	appToken string
}

// slackState is what Slack told about all accounts.
type slackState struct {
	slackRetry atomic.Int64
	slackFacts slackFacts
}

func newSlackApp(name, id, secret, appToken, redirect string) (slackApp, error) {
	var manifest struct {
		OAuth struct {
			Scopes struct {
				User []string `json:"user"`
			} `json:"scopes"`
		} `json:"oauth_config"`
	}
	u, err := url.Parse(redirect)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != callbackFor("slack") ||
		!validOAuthScheme(u) ||
		id == "" || secret == "" || appToken != "" && !strings.HasPrefix(appToken, "xapp-") || strings.ContainsAny(id+secret+appToken, " \n\r\t") ||
		json.Unmarshal(slackManifest, &manifest) != nil || len(manifest.OAuth.Scopes.User) == 0 {
		return slackApp{}, errors.New("check Slack client ID, secret, Socket Mode token and redirect URI")
	}
	return slackApp{name: name, appToken: appToken, client: oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: redirect, Scopes: manifest.OAuth.Scopes.User, Endpoint: oauth2.Endpoint{
		AuthURL: "https://slack.com/oauth/v2/authorize", TokenURL: "https://slack.com/api/oauth.v2.access", AuthStyle: oauth2.AuthStyleInHeader,
	}}}, nil
}

func (c *Service) slackApp(client string) (slackApp, bool) {
	apps := c.providers().slack
	i := slices.IndexFunc(apps, func(a slackApp) bool { return a.client.ClientID == client })
	if i < 0 {
		return slackApp{}, false
	}
	return apps[i], true
}

// Called with c.mu held. The existing callback consumes both the state and
// the browser cookie exactly once before contacting Slack.
func (c *Service) beginSlack(w http.ResponseWriter, r *http.Request, in change) {
	app, ok := c.slackApp(in.bound.App)
	if !ok {
		if len(c.providers().slack) == 0 {
			w.WriteHeader(404)
			return
		}
		app = c.providers().slack[0]
	}
	in.bound.App = ""
	client := app.client
	u, _ := url.Parse(client.RedirectURL)
	if r.Host != u.Host || r.Header.Get("Origin") != u.Scheme+"://"+u.Host {
		w.WriteHeader(421)
		return
	}
	if c.pending == nil {
		c.pending = map[string]flow{}
	}
	for k, f := range c.pending {
		if time.Now().After(f.expires) {
			delete(c.pending, k)
		}
	}
	if len(c.pending) >= 16 {
		w.WriteHeader(429)
		return
	}
	state := rand.Text()
	f := flow{expires: time.Now().Add(10 * time.Minute), cookie: rand.Text(), request: in, client: client}
	c.pending[state] = f
	http.SetCookie(w, &http.Cookie{Name: "wb_link", Value: f.cookie, Path: u.Path, MaxAge: 600, HttpOnly: true, Secure: u.Scheme == "https", SameSite: http.SameSiteLaxMode})
	scopes := strings.Join(client.Scopes, ",")
	client.Scopes = nil
	_ = json.MarshalWrite(w, map[string]string{"url": client.AuthCodeURL(state, oauth2.SetAuthURLParam("user_scope", scopes))})
}

var slackID = regexp.MustCompile("^[A-Z][A-Z0-9]{1,31}$")

func (c *Service) finishSlack(ctx context.Context, f flow, code string) error {
	form := url.Values{"code": {code}, "redirect_uri": {f.client.RedirectURL}, "grant_type": {"authorization_code"}}
	req, err := http.NewRequestWithContext(ctx, "POST", f.client.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return errDenied
	}
	req.SetBasicAuth(f.client.ClientID, f.client.ClientSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := noRedirect.Do(req)
	if err != nil {
		return errDenied
	}
	defer func() { _ = res.Body.Close() }()
	var reply struct {
		OK   bool   `json:"ok"`
		App  string `json:"app_id"`
		Team struct {
			ID string `json:"id"`
		} `json:"team"`
		User struct {
			ID      string `json:"id"`
			Access  string `json:"access_token"`
			Type    string `json:"token_type"`
			Scope   string `json:"scope"`
			Expires int    `json:"expires_in"`
		} `json:"authed_user"`
	}
	if res.StatusCode != 200 || json.UnmarshalRead(io.LimitReader(res.Body, 65536), &reply) != nil || !reply.OK || reply.User.Type != "user" || reply.User.Expires != 0 || !strings.HasPrefix(reply.User.Access, "xoxp-") || !slackID.MatchString(reply.Team.ID) || !slackID.MatchString(reply.User.ID) || !slackID.MatchString(reply.App) {
		return errDenied
	}
	granted := strings.Fields(strings.ReplaceAll(reply.User.Scope, ",", " "))
	for _, scope := range f.client.Scopes {
		if !slices.Contains(granted, scope) {
			return errDenied
		}
	}
	// Verify the user grant through the Beeper fork before saving anything.
	identity, err := slack.New(reply.User.Access, slack.OptionHTTPClient(noRedirect)).AuthTestContext(ctx)
	if err != nil || identity == nil || identity.BotID != "" || identity.UserID != reply.User.ID || identity.TeamID != reply.Team.ID {
		return errDenied
	}
	in := f.request
	if c.slackForm().Revision() != in.FormRev {
		return errDenied
	}
	in.bound.Token = reply.User.Access
	in.bound.Credentials = map[string]string{"client": f.client.ClientID, "app": reply.App, "user": reply.User.ID, "team": reply.Team.ID}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apply(ctx, in)
}

func checkSlackAccount(entry *settings.Entry, previous []settings.Entry) error {
	for _, old := range previous {
		if old.ID == entry.ID && entry.Token != "" && (entry.Credentials["user"] != old.Credentials["user"] || entry.Credentials["team"] != old.Credentials["team"]) {
			return settings.ErrConflict
		}
		if old.ID == entry.ID && entry.Token == "" {
			entry.Credentials = old.Credentials
		}
		if old.ID != entry.ID && entry.Token != "" && entry.Credentials["user"] == old.Credentials["user"] && entry.Credentials["team"] == old.Credentials["team"] {
			return settings.ErrConflict
		}
	}
	return nil
}

func (c *Service) slackForm() connector.Form {
	form := settings.Definition("slack")
	apps := c.providers().slack
	if !slices.ContainsFunc(apps, func(a slackApp) bool { return a.appToken != "" }) {
		form.Fields = slices.DeleteFunc(form.Fields, func(field connector.Field) bool { return field.Key == "events" })
	}
	if len(apps) > 1 {
		field := connector.Field{Key: "app", Type: "select", Label: "Slack app", Required: true, Hint: "Choose the app that is installed in this workspace."}
		for _, app := range apps {
			field.Options = append(field.Options, connector.Option{Value: app.client.ClientID, Label: app.name})
		}
		form.Fields = slices.Insert(slices.Clone(form.Fields), 1, field)
	}
	return form
}
