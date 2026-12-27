package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"waddleby.local/waddleby/connector/t3code"
	"waddleby.local/waddleby/settings"
)

const callbackPath = "/oauth/google/callback"

func GoogleExport(raw, redirect string) (*oauth2.Config, error) {
	var cfg struct {
		Web struct {
			ID        string   `json:"client_id"`
			Secret    string   `json:"client_secret"`
			Redirects []string `json:"redirect_uris"`
		} `json:"web"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || !slices.Contains(cfg.Web.Redirects, redirect) {
		return nil, errors.New("register the exact Google callback and download the updated web client JSON")
	}
	return googleClient(cfg.Web.ID, cfg.Web.Secret, redirect)
}
func validOAuthScheme(u *url.URL) bool {
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

func googleClient(id, secret, redirect string) (*oauth2.Config, error) {
	u, err := url.Parse(redirect)
	if err != nil || id == "" || secret == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != callbackPath || !validOAuthScheme(u) {
		return nil, errors.New("invalid Google web client settings")
	}
	return &oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: redirect, Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}}, nil
}

type flow struct {
	expires          time.Time
	verifier, cookie string
	request          change
	client           oauth2.Config
}

func (c *Service) begin(w http.ResponseWriter, r *http.Request, in change) {
	u, _ := url.Parse(c.Google.RedirectURL)
	// A loopback installation can expose the same host on two local
	// ports. The browser-bound cookie is scoped to the host and callback
	// path. Keep the registered redirect itself exact, including its port.
	local := u.Scheme == "http" && r.TLS == nil && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")
	requestOrigin := url.URL{Host: r.Host}
	if r.Host != u.Host && (!local || requestOrigin.Hostname() != u.Hostname()) {
		w.WriteHeader(421)
		return
	}
	if c.pending == nil {
		c.pending = map[string]flow{}
	}
	for state, f := range c.pending {
		if time.Now().After(f.expires) {
			delete(c.pending, state)
		}
	}
	if len(c.pending) >= 16 {
		w.WriteHeader(429)
		return
	}
	client := *c.Google
	client.Scopes = productScopes(in.Service, in.bound)
	state := rand.Text()
	f := flow{time.Now().Add(10 * time.Minute), oauth2.GenerateVerifier(), rand.Text(), in, client}
	c.pending[state] = f
	http.SetCookie(w, &http.Cookie{Name: "wb_link", Value: f.cookie, Path: callbackPath, MaxAge: 600, HttpOnly: true, Secure: u.Scheme == "https", SameSite: http.SameSiteLaxMode})
	link := client.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(f.verifier), oauth2.SetAuthURLParam("prompt", "select_account consent"))
	_ = json.MarshalWrite(w, map[string]string{"url": link})
}

func (c *Service) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	cookie, err := r.Cookie("wb_link")
	c.mu.Lock()
	f, ok := c.pending[state]
	if err != nil || !ok || r.URL.Path != callbackFor(f.request.Service) || cookie.Value != f.cookie || time.Now().After(f.expires) {
		c.mu.Unlock()
		w.WriteHeader(400)
		return
	}
	delete(c.pending, state)
	c.mu.Unlock()
	result := "cancelled"
	defer func() { http.Redirect(w, r, "/?linked="+result, http.StatusSeeOther) }()
	if q.Get("code") == "" {
		return
	}
	result = "failed"
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if f.request.Service == "slack" {
		if c.finishSlack(ctx, f, q.Get("code")) == nil {
			result = "linked"
		}
		return
	}
	if f.request.Service == t3code.ID {
		result = c.finishCoding(ctx, f, q.Get("code"))
		return
	}
	token, err := f.client.Exchange(context.WithValue(ctx, oauth2.HTTPClient, noRedirect), q.Get("code"), oauth2.VerifierOption(f.verifier))
	if err != nil || token.RefreshToken == "" {
		return
	}
	scopes := f.client.Scopes
	if granted, ok := token.Extra("scope").(string); ok && googleService(f.request.Service) {
		have := strings.Fields(granted)
		for _, scope := range scopes {
			if !slices.Contains(have, scope) {
				return
			}
		}
	}
	raw, _ := json.Marshal(grant{Client: f.client.ClientID, Refresh: token.RefreshToken, Scopes: scopes})
	f.request.bound.Token = string(raw)
	c.grants.Lock()
	defer c.grants.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if settings.Definition(f.request.Service).Revision() != f.request.FormRev {
		return
	}
	if c.apply(ctx, f.request) == nil {
		result = "linked"
	}
}
