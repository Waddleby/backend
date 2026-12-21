package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
	"waddleby.local/waddleby/connector/discord"
	"waddleby.local/waddleby/settings"
)

// Session material lives beside the profile settings, never in the config or
// any owner/native API response. The file is private to the chat container.
type discordSession struct {
	UserID   string `json:"userId"`
	Username string `json:"username,omitempty"`
	Token    string `json:"token"`
}

type discordSessions struct {
	Profiles map[string]discordSession `json:"profiles"`
}

type discordLogin struct {
	profile string
	client  *discord.Login

	// Terminal host-side outcomes that are not part of the wire handshake.
	mu       sync.Mutex
	state    string
	reason   string
	userID   string
	username string
}

// discordHost keeps the per-profile sign-in and background session state out
// of the settings contract. All fields are guarded by Service.mu.
type discordHost struct {
	discordJobs       sync.WaitGroup
	discordStopping   bool
	discordLogins     map[string]*discordLogin
	discordRunners    map[string]bool
	discordStatus     map[string]string
	discordHalted     map[string]bool
	discordWake       chan struct{}
	discordLoginStart func() *discord.Login
}

func (l *discordLogin) override(state, reason, userID, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state, l.reason, l.userID, l.username = state, reason, userID, username
}

func (l *discordLogin) snapshot() (string, string, string, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state, l.reason, l.userID, l.username
}

type discordLoginView struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	URL       string    `json:"url,omitempty"`
	QR        string    `json:"qr,omitempty"`
	UserID    string    `json:"userId,omitempty"`
	Username  string    `json:"username,omitempty"`
	Expires   time.Time `json:"expires,omitzero"`
	Connected bool      `json:"connected"`
}

func validDiscordSession(s discordSession) bool {
	return discord.ValidSnowflake(s.UserID) && s.Token != "" && len(s.Token) <= 4096 && !strings.ContainsAny(s.Token, " \r\n\t")
}

func (c *Service) readDiscordSessions() map[string]discordSession {
	data, err := settings.Read[discordSessions](c.accountDir("discord"), "sessions")
	out := make(map[string]discordSession, len(data.Profiles))
	if err == nil {
		for id, s := range data.Profiles {
			if validDiscordSession(s) {
				out[id] = s
			}
		}
	}
	return out
}

func (c *Service) saveDiscordSessions(sessions map[string]discordSession) error {
	return settings.Save(c.accountDir("discord"), "sessions", discordSessions{Profiles: sessions})
}

func (c *Service) dropDiscordSession(id string) {
	sessions := c.readDiscordSessions()
	if _, ok := sessions[id]; !ok {
		return
	}
	delete(sessions, id)
	if err := c.saveDiscordSessions(sessions); err != nil {
		c.setDiscordStatusLocked(id, "unavailable")
	}
}

// setDiscordStatusLocked records a host-side session state. c.mu must be held.
func (c *Service) setDiscordStatusLocked(id, state string) {
	if c.discordStatus == nil {
		c.discordStatus = map[string]string{}
	}
	c.discordStatus[id] = state
}

func (c *Service) discordProfile(id string) (settings.Entry, bool) {
	f, err := settings.Read[settings.File](c.accountDir("discord"), "config")
	if err != nil {
		return settings.Entry{}, false
	}
	for _, e := range f.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return settings.Entry{}, false
}

// wakeDiscordLocked wakes the background session manager. c.mu must be held.
func (c *Service) wakeDiscordLocked() {
	if c.discordWake == nil {
		c.discordWake = make(chan struct{}, 1)
	}
	select {
	case c.discordWake <- struct{}{}:
	default:
	}
}

// removeDiscordProfileLocked stops a removed profile's login and forgets its
// session. c.mu must be held.
func (c *Service) removeDiscordProfileLocked(id string) {
	if l := c.discordLogins[id]; l != nil {
		delete(c.discordLogins, id)
		l.client.Close()
	}
	c.dropDiscordSession(id)
	delete(c.discordStatus, id)
	delete(c.discordHalted, id)
	c.wakeDiscordLocked()
}

// resetDiscordProfileLocked clears per-profile runtime flags after an edit.
func (c *Service) resetDiscordProfileLocked(id string) {
	delete(c.discordStatus, id)
	delete(c.discordHalted, id)
	c.wakeDiscordLocked()
}

// RunDiscord supervises one persistent Gateway session per signed-in Discord
// profile. It retries transient transport failures, stops on invalid sessions
// or changed conversation access, and reacts to settings edits and sign-out.
func (c *Service) RunDiscord(ctx context.Context) error {
	if !c.Providers["discord"] {
		return nil
	}
	c.mu.Lock()
	if c.discordWake == nil {
		c.discordWake = make(chan struct{}, 1)
	}
	c.mu.Unlock()
	// Edits and session exits wake immediately. Recheck disk after transient read failures.
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		c.reconcileDiscord(ctx)
		select {
		case <-ctx.Done():
			c.mu.Lock()
			c.discordStopping = true
			for _, login := range c.discordLogins {
				login.client.Close()
			}
			c.mu.Unlock()
			c.discordJobs.Wait()
			return nil
		case <-c.discordWake:
		case <-ticker.C:
		}
	}
}

func (c *Service) reconcileDiscord(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || !c.Providers["discord"] {
		return
	}
	f, err := settings.Read[settings.File](c.accountDir("discord"), "config")
	if err != nil {
		return
	}
	sessions := c.readDiscordSessions()
	if c.discordRunners == nil {
		c.discordRunners = map[string]bool{}
	}
	for _, e := range f.Entries {
		if c.discordRunners[e.ID] || c.discordHalted[e.ID] {
			continue
		}
		s, ok := sessions[e.ID]
		if !ok || !validDiscordSession(s) {
			continue
		}
		if _, _, err := discord.PreferencesFor(e.Values); err != nil {
			continue
		}
		c.discordRunners[e.ID] = true
		c.discordJobs.Go(func() { c.runDiscordProfile(ctx, e.ID, s.UserID) })
	}
}

func (c *Service) runDiscordProfile(ctx context.Context, id, owner string) {
	defer func() {
		c.mu.Lock()
		delete(c.discordRunners, id)
		c.wakeDiscordLocked()
		c.mu.Unlock()
	}()
	delay := 30 * time.Second
	wait := func(d time.Duration) bool {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	for ctx.Err() == nil {
		f, err := settings.Read[settings.File](c.accountDir("discord"), "config")
		if err != nil {
			return
		}
		found := false
		for _, e := range f.Entries {
			if e.ID == id {
				found = true
				break
			}
		}
		if !found {
			return
		}
		c.mu.Lock()
		session, ok := c.readDiscordSessions()[id]
		halted := c.discordHalted[id]
		c.mu.Unlock()
		if !ok || !validDiscordSession(session) || halted || ctx.Err() != nil {
			return
		}
		if session.UserID != owner {
			return
		}
		c.mu.Lock()
		delete(c.discordStatus, id)
		c.mu.Unlock()
		token := session.Token
		err = c.serveDiscord(ctx, id, f.Rev, owner, func(linkCtx context.Context, client *discord.Client) error {
			return client.Run(linkCtx, token)
		})
		if ctx.Err() != nil {
			return
		}
		switch {
		case err == nil:
			return
		case errors.Is(err, discord.ErrSession):
			c.mu.Lock()
			c.dropDiscordSession(id)
			c.setDiscordStatusLocked(id, "expired")
			c.mu.Unlock()
			return
		case errors.Is(err, discord.ErrScope):
			c.mu.Lock()
			c.setDiscordStatusLocked(id, "scope")
			if c.discordHalted == nil {
				c.discordHalted = map[string]bool{}
			}
			c.discordHalted[id] = true
			c.mu.Unlock()
			return
		case errors.Is(err, settings.ErrConflict):
			if !wait(100 * time.Millisecond) {
				return
			}
		case errors.Is(err, errDenied):
			// Another active profile already owns this Discord principal, or
			// the connector was disabled. Wait for a profile edit or sign-out.
			c.mu.Lock()
			if _, exists := c.readDiscordSessions()[id]; exists {
				c.setDiscordStatusLocked(id, "unavailable")
				if c.discordHalted == nil {
					c.discordHalted = map[string]bool{}
				}
				c.discordHalted[id] = true
			}
			c.mu.Unlock()
			return
		case errors.Is(err, context.Canceled), errors.Is(err, discord.ErrRunning):
			if !wait(50 * time.Millisecond) {
				return
			}
		default:
			// Run already retried six short connections. Give Discord a
			// longer pause before trying the profile again.
			c.mu.Lock()
			c.setDiscordStatusLocked(id, "retrying")
			c.mu.Unlock()
			if !wait(delay) {
				return
			}
			delay = min(delay*2, 5*time.Minute)
		}
	}
}

// discordLoginStatus combines the pending handshake with the running session.
// c.mu must be held while reading maps; the returned view is safe for browsers.
func (c *Service) discordLoginStatus(id string) discordLoginView {
	c.mu.Lock()
	provider := c.Providers["discord"]
	online := c.discordOnline(id)
	sessions := c.readDiscordSessions()
	session, hasSession := sessions[id]
	hostState := c.discordStatus[id]
	l := c.discordLogins[id]
	c.mu.Unlock()
	if !provider {
		return discordLoginView{}
	}
	view := discordLoginView{ID: id, Connected: online}
	if l != nil {
		state, reason, userID, username := l.snapshot()
		status := l.client.Status()
		if state == "" {
			state, reason = status.State, status.Reason
		}
		if state == "completed" {
			if online {
				state = "connected"
			} else {
				state = "connecting"
			}
		}
		view.State, view.Reason = state, reason
		view.Expires = status.Expires
		view.UserID, view.Username = status.UserID, status.Username
		if userID != "" {
			view.UserID = userID
		}
		if username != "" {
			view.Username = username
		}
		if state == "qr" || state == "scanned" {
			view.URL = status.URL
			if status.URL != "" {
				if png, err := qrcode.Encode(status.URL, qrcode.Medium, 512); err == nil {
					view.QR = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
				}
			}
		}
		if view.UserID == "" && hasSession {
			view.UserID, view.Username = session.UserID, session.Username
		}
		if state == "connected" || state == "connecting" {
			view.Connected = online
		}
		return view
	}
	switch {
	case online:
		view.State = "connected"
		view.UserID, view.Username = session.UserID, session.Username
	case hasSession:
		view.State = hostState
		if view.State == "" || view.State == "expired" {
			view.State = "connecting"
		}
		view.UserID, view.Username = session.UserID, session.Username
	case hostState != "":
		view.State = hostState
	default:
		view.State = "idle"
	}
	return view
}

func (c *Service) newDiscordLogin() *discord.Login {
	if c.discordLoginStart != nil {
		return c.discordLoginStart()
	}
	return discord.StartLogin(context.Background(), discord.LoginConfig{})
}

func discordLoginPending(state string) bool {
	switch state {
	case "starting", "qr", "scanned", "approving":
		return true
	}
	return false
}

// discordLoginRoute is the authenticated owner settings endpoint for one
// profile's QR sign-in. The token never leaves the server.
func (c *Service) discordLoginRoute(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == "GET" {
		id := r.URL.Query().Get("id")
		if id == "" || len(id) > 64 {
			w.WriteHeader(400)
			return
		}
		c.mu.Lock()
		_, exists := c.discordProfile(id)
		c.mu.Unlock()
		if !exists || !c.Providers["discord"] {
			w.WriteHeader(404)
			return
		}
		view := c.discordLoginStatus(id)
		_ = json.MarshalWrite(w, view)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(400)
		return
	}
	var in struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	result := http.MaxBytesReader(w, r.Body, 4096)
	data, err := io.ReadAll(result)
	if err != nil || json.Unmarshal(data, &in, json.RejectUnknownMembers(true)) != nil || in.ID == "" || len(in.ID) > 64 {
		w.WriteHeader(400)
		return
	}
	switch in.Action {
	case "begin":
		c.beginDiscordLogin(w, in.ID)
	case "cancel":
		c.cancelDiscordLogin(w, in.ID)
	case "signout":
		c.signOutDiscord(w, in.ID)
	default:
		w.WriteHeader(400)
	}
}

func (c *Service) beginDiscordLogin(w http.ResponseWriter, id string) {
	if !c.Providers["discord"] {
		w.WriteHeader(404)
		return
	}
	c.mu.Lock()
	if c.discordStopping {
		c.mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	entry, exists := c.discordProfile(id)
	if !exists {
		c.mu.Unlock()
		w.WriteHeader(404)
		return
	}
	if _, _, err := discord.PreferencesFor(entry.Values); err != nil {
		c.mu.Unlock()
		w.WriteHeader(422)
		return
	}
	if c.discordOnline(id) {
		c.mu.Unlock()
		view := c.discordLoginStatus(id)
		_ = json.MarshalWrite(w, view)
		return
	}
	if l := c.discordLogins[id]; l != nil {
		state, reason, _, _ := l.snapshot()
		status := l.client.Status()
		if state == "" {
			state = status.State
		}
		if discordLoginPending(state) && reason == "" {
			c.mu.Unlock()
			view := c.discordLoginStatus(id)
			_ = json.MarshalWrite(w, view)
			return
		}
	}
	login := &discordLogin{profile: id, client: c.newDiscordLogin()}
	if c.discordLogins == nil {
		c.discordLogins = map[string]*discordLogin{}
	}
	c.discordLogins[id] = login
	c.wakeDiscordLocked()
	c.discordJobs.Go(func() { c.watchDiscordLogin(id, login) })
	c.mu.Unlock()
	view := c.discordLoginStatus(id)
	_ = json.MarshalWrite(w, view)
}

func (c *Service) watchDiscordLogin(id string, l *discordLogin) {
	identity, err := l.client.Wait(context.Background())
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.discordLogins[id] != l {
		return
	}
	if err != nil {
		// The handshake keeps its terminal status for the next owner poll.
		return
	}
	entry, ok := c.discordProfile(id)
	if !ok {
		delete(c.discordLogins, id)
		l.client.Close()
		return
	}
	if _, _, err := discord.PreferencesFor(entry.Values); err != nil {
		l.override("failed", "rejected", identity.UserID, identity.Username)
		return
	}
	sessions := c.readDiscordSessions()
	for other, s := range sessions {
		if other != id && s.UserID == identity.UserID {
			l.override("failed", "account_in_use", identity.UserID, identity.Username)
			return
		}
	}
	sessions[id] = discordSession{UserID: identity.UserID, Username: identity.Username, Token: identity.Token}
	if err := c.saveDiscordSessions(sessions); err != nil {
		l.override("failed", "unavailable", identity.UserID, identity.Username)
		return
	}
	delete(c.discordLogins, id)
	delete(c.discordStatus, id)
	delete(c.discordHalted, id)
	c.detachDiscord(id)
	c.wakeDiscordLocked()
}

func (c *Service) cancelDiscordLogin(w http.ResponseWriter, id string) {
	c.mu.Lock()
	_, exists := c.discordProfile(id)
	if !exists || !c.Providers["discord"] {
		c.mu.Unlock()
		w.WriteHeader(404)
		return
	}
	if l := c.discordLogins[id]; l != nil {
		delete(c.discordLogins, id)
		l.client.Close()
	}
	delete(c.discordStatus, id)
	c.wakeDiscordLocked()
	c.mu.Unlock()
	w.WriteHeader(204)
}

func (c *Service) signOutDiscord(w http.ResponseWriter, id string) {
	if !c.Providers["discord"] {
		w.WriteHeader(404)
		return
	}
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	_, exists := c.discordProfile(id)
	if !exists {
		c.mu.Unlock()
		w.WriteHeader(404)
		return
	}
	if l := c.discordLogins[id]; l != nil {
		delete(c.discordLogins, id)
		l.client.Close()
	}
	c.detachDiscord(id)
	c.dropDiscordSession(id)
	delete(c.discordStatus, id)
	delete(c.discordHalted, id)
	c.wakeDiscordLocked()
	c.mu.Unlock()
	w.WriteHeader(204)
}
