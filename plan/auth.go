// Package plan runs one owner’s Responses requests on their ChatGPT plan.
// Browser credentials never enter the application or benchmark reports.
package plan

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

const issuer = "https://auth.openai.com"
const api = "https://api.openai.com/v1"
const permission = "chatgpt.tokens.use.direct"
const registration = "dynamic_agent_client"

var client = &http.Client{Timeout: 100 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type grant struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	ID      string `json:"id_token"`
	Scope   string `json:"scope"`
	Expires int64  `json:"expires_in"`
}
type connection struct {
	Host, ClientID, Subject string
	Until                   time.Time
	Token                   grant
	// Requests with the same value reach the same prompt cache. Never saved.
	session string
}

// headers identify the account and the cache. The plan endpoint ignores
// prompt_cache_key. Without a session every new connection starts cold.
func (a *connection) headers() http.Header {
	h := http.Header{"Authorization": {"Bearer " + a.Token.Access}}
	if a.session != "" {
		h.Set("Session-Id", a.session)
	}
	return h
}

func randomValue() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}
func newHost() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
func save(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".waddleby-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func withAccount(ctx context.Context, dir string, create bool, run func(*connection, string) error) error {
	if dir == "" {
		root, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(root, "Waddleby", "PlanProbe")
	}
	if !filepath.IsAbs(dir) {
		return errors.New("plan directory must be absolute")
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("need a private configuration directory")
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("cannot lock private registration directory")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("another sign-in operation is in progress")
		case <-time.After(20 * time.Millisecond):
		}
	}
	path := filepath.Join(dir, "connection.json")
	var a connection
	b, err := os.ReadFile(path)
	if create && errors.Is(err, os.ErrNotExist) {
		a.Host = newHost()
		if err = save(path, a); err != nil {
			return err
		}
	} else if err != nil || json.Unmarshal(b, &a) != nil || a.Host == "" {
		return signedOut("cannot read registration")
	}
	return run(&a, path)
}
func exchange(ctx context.Context, form url.Values) (grant, error) {
	var token grant
	req, err := http.NewRequestWithContext(ctx, "POST", issuer+"/api/accounts/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return token, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return token, refusal{errors.New("token exchange connection failed"), turn.Outage}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		err := fmt.Errorf("token exchange HTTP %d, sign in again", resp.StatusCode)
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			return token, refusal{err, turn.Outage}
		}
		return token, refusal{err, turn.SignedOut}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&token) != nil || token.Access == "" || token.Expires < 1 {
		return token, errors.New("incomplete token response")
	}
	return token, nil
}
func (a *connection) authorize(ctx context.Context, path string) error {
	if a.Token.Access == "" || !slices.Contains(strings.Fields(a.Token.Scope), permission) {
		return signedOut("ChatGPT plan permission required. Run login")
	}
	if time.Until(a.Until) > 2*time.Minute {
		return nil
	}
	if a.Token.Refresh == "" {
		return signedOut("session expired. Run login")
	}
	t, err := exchange(ctx, url.Values{"grant_type": {"refresh_token"}, "client_id": {a.ClientID}, "resource": {api}, "refresh_token": {a.Token.Refresh}})
	if err != nil {
		return err
	}
	if t.Scope == "" {
		t.Scope = a.Token.Scope
	}
	if t.Refresh == "" {
		return signedOut("no replacement session. Run login")
	}
	if t.ID == "" {
		t.ID = a.Token.ID
	}
	a.Token = t
	a.Until = time.Now().Add(time.Duration(t.Expires) * time.Second)
	if err := save(path, a); err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(t.Scope), permission) {
		return signedOut("plan permission was not renewed")
	}
	return nil
}
func callbackID(q url.Values, state, existing string) (string, error) {
	if len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", errors.New("invalid authorization state")
	}
	if q.Has("error") || len(q["code"]) != 1 || q.Get("code") == "" || len(q["client_id"]) > 1 {
		return "", errors.New("authorization canceled or denied")
	}
	id := q.Get("client_id")
	if id == "" {
		id = existing
	}
	if id == "" || id == registration || existing != "" && id != existing {
		return "", errors.New("invalid issued client")
	}
	return id, nil
}

type pendingLogin struct {
	state, nonce, verifier, callback, host, subject, clientID string
	expires                                                   time.Time
}

func (a *connection) beginLogin(callback string) (pending pendingLogin, link string) {
	pending = pendingLogin{randomValue(), randomValue(), randomValue(), callback, a.Host, a.Subject, a.ClientID, time.Now().Add(10 * time.Minute)}
	state, nonce, verifier := pending.state, pending.nonce, pending.verifier
	hash := sha256.Sum256([]byte(verifier))
	q := url.Values{"response_type": {"code"}, "scope": {"openid profile email offline_access resource.invoke " + permission}, "resource": {api}, "state": {state}, "nonce": {nonce}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "redirect_uri": {pending.callback}, "ext_agent_host_id": {a.Host}}
	if a.ClientID == "" {
		q.Set("client_id", registration)
		q.Set("agent_name_hint", "Waddleby")
	} else {
		q.Set("client_id", a.ClientID)
	}

	return pending, issuer + "/api/accounts/authorize?" + q.Encode()
}
func (pending pendingLogin) finish(ctx context.Context, a *connection, path string, args url.Values) error {
	if time.Now().After(pending.expires) || a.Host != pending.host || a.ClientID != pending.clientID || a.Subject != pending.subject {
		return errors.New("sign-in expired or changed")
	}
	state, nonce, verifier, callback := pending.state, pending.nonce, pending.verifier, pending.callback
	id, err := callbackID(args, state, a.ClientID)
	if err != nil {
		return err
	}
	t, err := exchange(ctx, url.Values{"grant_type": {"authorization_code"}, "client_id": {id}, "redirect_uri": {callback}, "resource": {api}, "code": {args.Get("code")}, "code_verifier": {verifier}})
	if err != nil {
		return err
	}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), issuer+"/.well-known/jwks.json")
	v := oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: id, SupportedSigningAlgs: []string{"RS256"}})
	identity, err := v.Verify(ctx, t.ID)
	if err != nil || identity.Nonce != nonce || identity.Subject == "" || a.Subject != "" && identity.Subject != a.Subject {
		return errors.New("could not verify the selected account")
	}
	if !slices.Contains(strings.Fields(t.Scope), permission) {
		return errors.New("ChatGPT plan usage was not authorized")
	}
	return save(path, connection{Host: a.Host, ClientID: id, Subject: identity.Subject, Until: time.Now().Add(time.Duration(t.Expires) * time.Second), Token: t})
}

func (a *connection) login(ctx context.Context, path string) error {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	local := "http://" + l.Addr().String()
	callback := local + "/auth/callback"
	pending, link := a.beginLogin(callback)
	result := make(chan error, 1)
	mux := http.NewServeMux()
	start := "/connect/" + randomValue()
	mux.HandleFunc("GET "+start, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != l.Addr().String() {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Location", link)
		w.WriteHeader(302)
	})
	claimed := make(chan struct{}, 1)
	mux.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		args := r.URL.Query()
		if r.Host != l.Addr().String() || args.Get("state") != pending.state {
			http.Error(w, "Invalid login attempt.", 400)
			return
		}
		select {
		case claimed <- struct{}{}:
		default:
			w.WriteHeader(409)
			return
		}
		err := pending.finish(ctx, a, path, args)
		if err != nil {
			http.Error(w, err.Error(), 400)
		} else {
			_, _ = fmt.Fprintln(w, "Waddleby connected. You may close this tab.")
		}
		result <- err
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 8 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(stop); err != nil {
			_ = srv.Close()
		}
	}()
	if err = exec.Command("open", local+start).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "Continue with ChatGPT on this host:", local+start)
	}
	fmt.Println("Waiting for approval in the system browser.")
	select {
	case err = <-result:
		return err
	case err = <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Retain the registration for later sign-in, but never keep using a grant
// after the local owner has disconnected it.
func (a *connection) logout(ctx context.Context, path string) error {
	old := a.Token
	a.Token = grant{}
	a.Until = time.Time{}
	if err := save(path, a); err != nil {
		return err
	}
	if old.Refresh == "" {
		return nil
	}
	failed := errors.New("cleared locally, check connected apps in ChatGPT Settings to finish revocation")
	req, err := http.NewRequestWithContext(ctx, "GET", issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return failed
	}
	res, err := client.Do(req)
	if err != nil {
		return failed
	}
	defer func() { _ = res.Body.Close() }()
	var config struct {
		Issuer     string
		Revocation string `json:"revocation_endpoint"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&config) != nil || config.Issuer != issuer || !strings.HasPrefix(config.Revocation, issuer+"/") {
		return failed
	}
	form := url.Values{"token": {old.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {a.ClientID}}
	req, err = http.NewRequestWithContext(ctx, "POST", config.Revocation, strings.NewReader(form.Encode()))
	if err != nil {
		return failed
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err = client.Do(req)
	if err != nil {
		return failed
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return failed
	}
	return nil
}

func Account(ctx context.Context, dir, action string) error {
	return withAccount(ctx, dir, action == "login", func(a *connection, path string) error {
		switch action {
		case "login":
			return a.login(ctx, path)
		case "logout":
			return a.logout(ctx, path)
		default:
			return errors.New("expected login or logout")
		}
	})
}

// Offer tells whether the plan lists a model that this configuration uses.
type Offer struct {
	inference.ModelUse
	Available bool `json:"available"`
}

// Offers reads the plan's model list once. It runs no model.
func Offers(ctx context.Context, dir string, profiles inference.Profiles) ([]Offer, error) {
	var a connection
	// Turns wait for this lock, so the request happens after it.
	if err := withAccount(ctx, dir, false, func(v *connection, path string) error {
		err := v.authorize(ctx, path)
		a = *v
		return err
	}); err != nil {
		return nil, err
	}
	// The settings page waits for this.
	ctx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	names, err := a.models(ctx)
	if err != nil {
		return nil, err
	}
	var offers []Offer
	for _, use := range profiles.Models() {
		offers = append(offers, Offer{use, slices.Contains(names, use.Model)})
	}
	return offers, nil
}
