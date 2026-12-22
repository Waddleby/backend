package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"waddleby.local/waddleby/connector/daily"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
)

type grant struct {
	Client  string   `json:"client_id"`
	Secret  string   `json:"client_secret"`
	Refresh string   `json:"refresh_token"`
	Scopes  []string `json:"scopes,omitempty"`
}
type target struct {
	ID      string
	Service string
	Name    string
	URL     string
	Token   string
	Allowed []string
	Entry   settings.Entry
}

func (t target) binding() string {
	t.Entry.Watch, t.Entry.Tickets, t.Entry.TravelRev = nil, nil, ""
	// Private key for account-specific policy. Never expose a credential hash.
	if t.Entry.GrantID != "" {
		t.Token = ""
		t.Entry.Token = ""
	}
	data, _ := json.Marshal(t, json.Deterministic(true))
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (c *Service) targets() ([]target, error) {
	var out []target
	for _, s := range c.Servers {
		out = append(out, target{ID: "host_" + s.Name, Name: s.Name, Service: "host", URL: s.URL, Token: c.Tokens[s.Name], Allowed: s.Tools})
	}
	providers := []string{"gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides", "github", "linear", "notion", "homeassistant", "slack", "discord", "mcp"}
	for id := range daily.Adapters {
		providers = append(providers, id)
	}
	slices.Sort(providers)
	for _, provider := range providers {
		if googleService(provider) && c.Google == nil || !googleService(provider) && provider != "mcp" && !daily.Known(provider) && !c.Providers[provider] {
			continue
		}
		f, err := settings.Read[settings.File](c.accountDir(provider), "config")
		if err != nil {
			return nil, err
		}
		for _, e := range f.Entries {
			add := func(service, endpoint string, allow []string) {
				t := target{ID: e.ID, Name: e.Name, Service: service, URL: endpoint, Token: e.Token, Allowed: allow, Entry: e}
				out = append(out, t)
			}
			if daily.Known(provider) {
				add(provider, "", nil)
				continue
			}
			switch provider {
			case "discord":
				if c.discordOnline(e.ID) {
					e.GrantID = c.discordLinks[e.ID].grant
					add("discord", "", nil)
				}

			case "gmail", "calendar", "drive", "meet", "contacts", "tasks", "docs", "sheets", "slides":
				out = append(out, googleTarget(provider, e))
			case "github", "linear":
				endpoint := map[string]string{"github": "https://api.githubcopilot.com/mcp/", "linear": "https://mcp.linear.app/mcp"}[provider]
				if !e.Write {
					endpoint = strings.TrimSuffix(endpoint, "/") + "/readonly"
				}
				add(provider, endpoint, nil)
			case "homeassistant":
				add(provider, strings.TrimSuffix(strings.TrimRight(e.URL, "/"), "/api/mcp")+"/api/mcp", nil)
			case "slack":
				if c.slack != nil && e.Credentials["client"] == c.slack.client.ClientID {
					add("slack", "", nil)
				}
			case "notion":
				add(provider, "https://mcp.notion.com/mcp", nil)
			case "mcp":
				if len(e.Tools) > 0 {
					add(provider, e.URL, e.Tools)
				}
			}
		}
	}
	return out, nil
}

// Known reads are pinned by provider and exact name. Unclassified tools can
// only be blocked or reviewed individually, even with a readOnlyHint.
func (t target) read(tool mcpclient.Tool) bool {
	if daily.Known(t.Service) {
		return isDailyRead(t.Service, tool)
	}
	switch t.Service {
	case "discord":
		return tool.Name == discord.ListTool
	case "gmail":
		switch tool.Name {
		case "get_message", "get_thread", "list_labels", "search_threads", "list_drafts", "get_draft", "list_filters":
			return true
		}
	case "docs":
		return tool.Name == "read_document"
	case "sheets":
		return tool.Name == "read_range"
	case "slides":
		return tool.Name == "read_presentation"
	case "tasks":
		return tool.Name == "list_task_lists" || tool.Name == "list_tasks" || tool.Name == "get_task"
	case "contacts":
		return tool.Name == "search_contacts" || tool.Name == "get_contact" || tool.Name == "search_directory" || tool.Name == "search_other_contacts"
	case "meet":
		return tool.Name == "check_meet_transcript" || tool.Name == "read_meet_transcript"
	case "calendar":
		switch tool.Name {
		case "get_event", "list_events", "search_events", "list_calendars", "suggest_time":
			return true
		}
	case "drive":
		switch tool.Name {
		case "list_file_comments", "get_file_metadata", "get_file_permissions", "get_shared_drive_metadata", "list_file_revisions", "list_recent_files", "list_shared_drives", "read_file_content", "search_files":
			return true
		}
	case "github":
		switch tool.Name {
		case "get_me", "list_notifications", "get_notification_details", "list_issues", "issue_read", "list_pull_requests", "pull_request_read", "search_issues", "search_pull_requests", "search_repositories", "get_file_contents", "list_commits", "get_commit":
			return true
		}
	case "linear":
		switch tool.Name {
		case "get_issue", "list_issues", "list_comments", "get_project", "list_projects", "get_document", "list_documents", "list_teams", "list_users", "get_user", "list_cycles", "search_documentation":
			return true
		}
	case "slack":
		switch tool.Name {
		case "slack_read_channel", "slack_read_thread", "slack_get_reactions", "slack_read_user_profile", "slack_list_user_channels":
			return true
		}
	case "notion":
		switch tool.Name {
		case "notion-search", "notion-fetch", "notion-get-comments", "notion-get-users", "notion-get-teams":
			return true
		}
	case "homeassistant":
		return tool.Name == "GetLiveContext" || tool.Name == "HassGetState"
	case "host", "mcp":
		return tool.Read
	}
	return false
}

var noRedirect = &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type tokenRefresh struct {
	done                    chan struct{}
	grant, grantID, service string
	access                  string
	err                     error
}

type oauthCache struct {
	sync.Mutex
	items      map[string]*oauth2.Token
	refreshing map[string]*tokenRefresh
}

func (c *Service) accountToken(ctx context.Context, t target) (string, error) {
	return c.oauthToken(ctx, t, t.Entry.ID)
}
func (c *Service) connect(ctx context.Context, t target) (*mcpclient.Remote, error) {
	token := t.Token
	switch t.Service {
	case "notion":
		var err error
		token, err = c.accountToken(ctx, t)
		if err != nil {
			return nil, err
		}
	}
	if googleService(t.Service) {
		return nil, errDenied
	}
	var header http.Header
	if t.Service == "github" {
		// GitHub leaves notifications out of its default tools. Automatic
		// checks and webhooks depend on them.
		header = http.Header{"X-Mcp-Toolsets": {"default,notifications"}}
	}
	return mcpclient.Connect(ctx, t.URL, token, t.Allowed, header)
}
func (c *Service) oauthToken(ctx context.Context, t target, key string) (string, error) {
	var g grant
	if json.Unmarshal([]byte(t.Token), &g) != nil || g.Refresh == "" {
		return "", settings.ErrInvalid
	}
	var cfg oauth2.Config
	if t.Service == "notion" {
		cfg = notionClient(g.Client, "")
	} else {
		if c.Google == nil || g.Client != c.Google.ClientID {
			return "", settings.ErrInvalid
		}
		cfg = *c.Google
	}
	// A refresh can rotate credentials. Serialize it per entry without
	// blocking readers of unrelated accounts or holding a lock across HTTP.
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		c.oauth.Lock()
		if old := c.oauth.items[key]; old != nil && old.RefreshToken == g.Refresh && old.Valid() {
			c.oauth.Unlock()
			return old.AccessToken, nil
		}
		if active := c.oauth.refreshing[key]; active != nil {
			c.oauth.Unlock()
			select {
			case <-active.done:
				if err := ctx.Err(); err != nil {
					return "", err
				}
				// The issuer may have consumed the original token. Share only
				// with callers that observed this exact registration.
				if active.grant == t.Token && active.grantID == t.Entry.GrantID && active.service == t.Service {
					return active.access, active.err
				}
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if c.oauth.refreshing == nil {
			c.oauth.refreshing = make(map[string]*tokenRefresh)
		}
		active := &tokenRefresh{done: make(chan struct{}), grant: t.Token, grantID: t.Entry.GrantID, service: t.Service}
		c.oauth.refreshing[key] = active
		c.oauth.Unlock()
		// Once sent, an exchange may consume a single-use token. Finish it
		// even if the initiating request leaves, then honor its cancellation.
		exchange, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		active.access, active.err = c.refreshToken(exchange, t, key, cfg, g)
		cancel()
		c.oauth.Lock()
		delete(c.oauth.refreshing, key)
		close(active.done)
		c.oauth.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return active.access, active.err
	}
}

func (c *Service) refreshToken(ctx context.Context, t target, key string, cfg oauth2.Config, g grant) (string, error) {
	old := &oauth2.Token{RefreshToken: g.Refresh}
	next, err := cfg.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, noRedirect), old).Token()
	if err != nil {
		if response, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
			if response.ErrorCode == "invalid_grant" {
				return "", mcpclient.ErrSignIn
			}
			if delay, ok := mcpclient.RetryAfter(response.Response, time.Now()); ok {
				return "", delay
			}
		}
		return "", mcpclient.TransportError(err)
	}
	if next.RefreshToken != "" && next.RefreshToken != g.Refresh {
		// Notion rotates refresh tokens. Keep the same account policy on rotation.
		if err = c.rotate(t, next.RefreshToken); err != nil {
			return "", err
		}
	}
	c.oauth.Lock()
	if c.oauth.items == nil {
		c.oauth.items = make(map[string]*oauth2.Token)
	}
	c.oauth.items[key] = next
	c.oauth.Unlock()
	return next.AccessToken, nil
}
func notionClient(id, redirect string) oauth2.Config {
	return oauth2.Config{ClientID: id, RedirectURL: redirect, Endpoint: oauth2.Endpoint{AuthURL: "https://mcp.notion.com/authorize", TokenURL: "https://mcp.notion.com/token", AuthStyle: oauth2.AuthStyleInParams}}
}
func (c *Service) beginNotion(w http.ResponseWriter, r *http.Request, in change) {
	origin, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || origin.Host != r.Host || origin.User != nil || !validOAuthScheme(origin) {
		w.WriteHeader(421)
		return
	}
	const path = "/oauth/notion/callback"
	redirect := origin.Scheme + "://" + origin.Host + path
	body, _ := json.Marshal(map[string]any{"client_name": "Waddleby", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
	req, err := http.NewRequestWithContext(r.Context(), "POST", "https://mcp.notion.com/register", strings.NewReader(string(body)))
	if err != nil {
		w.WriteHeader(502)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := noRedirect.Do(req)
	if err != nil {
		w.WriteHeader(502)
		return
	}
	defer func() { _ = res.Body.Close() }()
	var info struct {
		ID string `json:"client_id"`
	}
	if res.StatusCode/100 != 2 || json.UnmarshalRead(http.MaxBytesReader(nil, res.Body, 65536), &info) != nil || info.ID == "" {
		w.WriteHeader(502)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	file, err := settings.Read[settings.File](c.accountDir(in.Service), "config")
	if err != nil || file.Rev != in.Rev {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if c.pending == nil {
		c.pending = map[string]flow{}
	}
	for id, f := range c.pending {
		if time.Now().After(f.expires) {
			delete(c.pending, id)
		}
	}
	if len(c.pending) >= 16 {
		w.WriteHeader(429)
		return
	}
	state := rand.Text()
	f := flow{time.Now().Add(10 * time.Minute), oauth2.GenerateVerifier(), rand.Text(), in, notionClient(info.ID, redirect)}
	c.pending[state] = f
	http.SetCookie(w, &http.Cookie{Name: "wb_link", Value: f.cookie, Path: path, MaxAge: 600, HttpOnly: true, Secure: origin.Scheme == "https", SameSite: http.SameSiteLaxMode})
	link := f.client.AuthCodeURL(state, oauth2.S256ChallengeOption(f.verifier), oauth2.SetAuthURLParam("resource", "https://mcp.notion.com/mcp"))
	_ = json.MarshalWrite(w, map[string]string{"url": link})
}

func (c *Service) rotate(t target, refresh string) error {
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	dir := c.accountDir(t.Service)
	f, err := settings.Read[settings.File](dir, "config")
	if err != nil {
		return err
	}
	for i, e := range f.Entries {
		if e.ID != t.Entry.ID || e.Token != t.Token {
			continue
		}
		var g grant
		if json.Unmarshal([]byte(e.Token), &g) != nil {
			return errDenied
		}
		g.Refresh = refresh
		data, _ := json.Marshal(g)
		f.Entries[i].Token = string(data)
		return settings.Save(dir, "config", f)
	}
	return errDenied
}
