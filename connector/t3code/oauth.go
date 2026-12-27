package t3code

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Grant is a finished sign-in. T3 Code offers no renewal, so the owner signs
// in again before Expires.
type Grant struct {
	Token   string    `json:"access_token"`
	Client  string    `json:"client_id"`
	Expires time.Time `json:"expires"`
}

const readScope = "orchestration:read"

// Endpoints are always on the address the owner entered. The server lists its
// own, and a different one would send the sign-in elsewhere.
type Endpoints struct{ Authorize, Token, Resource string }

func fetch(ctx context.Context, method, address, kind string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return ErrConfig
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	res, err := direct.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode/100 != 2 {
		return ErrRequest
	}
	if out == nil {
		return nil
	}
	if json.UnmarshalRead(io.LimitReader(res.Body, 64<<10), out) != nil {
		return ErrRequest
	}
	return nil
}

// Register introduces this server to T3 Code and returns a client ID. T3 Code
// stores nothing for it.
func Register(ctx context.Context, address, redirect string) (string, Endpoints, error) {
	origin := Origin(address)
	if origin == "" {
		return "", Endpoints{}, ErrConfig
	}
	var meta struct {
		Issuer    string `json:"issuer"`
		Authorize string `json:"authorization_endpoint"`
		Token     string `json:"token_endpoint"`
		Register  string `json:"registration_endpoint"`
	}
	if err := fetch(ctx, http.MethodGet, origin+"/.well-known/oauth-authorization-server", "", nil, &meta); err != nil {
		return "", Endpoints{}, err
	}
	if meta.Issuer != origin {
		return "", Endpoints{}, ErrConfig
	}
	for _, endpoint := range []string{meta.Authorize, meta.Token, meta.Register} {
		if !strings.HasPrefix(endpoint, origin+"/") {
			return "", Endpoints{}, ErrConfig
		}
	}
	body, _ := json.Marshal(map[string]any{"client_name": "Waddleby", "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code"}, "response_types": []string{"code"}})
	var client struct {
		ID string `json:"client_id"`
	}
	if err := fetch(ctx, http.MethodPost, meta.Register, "application/json", body, &client); err != nil {
		return "", Endpoints{}, err
	}
	if client.ID == "" || len(client.ID) > 4096 {
		return "", Endpoints{}, ErrRequest
	}
	return client.ID, Endpoints{meta.Authorize, meta.Token, origin + "/mcp"}, nil
}

// Exchange turns the code into a grant. It refuses one that can do more than
// read, and ends that session right away.
func Exchange(ctx context.Context, e Endpoints, client, redirect, code, verifier string) (Grant, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "client_id": {client}, "code_verifier": {verifier}, "resource": {e.Resource}}
	var reply struct {
		Token   string  `json:"access_token"`
		Type    string  `json:"token_type"`
		Expires float64 `json:"expires_in"`
		Scope   string  `json:"scope"`
	}
	if err := fetch(ctx, http.MethodPost, e.Token, "application/x-www-form-urlencoded", []byte(form.Encode()), &reply); err != nil {
		return Grant{}, err
	}
	if reply.Token == "" || len(reply.Token) > 4096 || !strings.EqualFold(reply.Type, "bearer") || reply.Expires < 60 {
		return Grant{}, ErrRequest
	}
	if strings.TrimSpace(reply.Scope) != readScope {
		Revoke(ctx, strings.TrimSuffix(e.Resource, "/mcp"), reply.Token)
		return Grant{}, ErrAccess
	}
	return Grant{Token: reply.Token, Client: client, Expires: time.Now().Add(time.Duration(reply.Expires) * time.Second).UTC().Truncate(time.Second)}, nil
}

// Revoke ends a session, so it leaves the owner's list in T3 Code. The token
// is forgotten here whether or not the server can be reached.
func Revoke(ctx context.Context, address, token string) {
	if origin := Origin(address); origin != "" && token != "" {
		_ = fetch(ctx, http.MethodPost, origin+"/oauth/mcp/revoke", "application/x-www-form-urlencoded", []byte(url.Values{"token": {token}}.Encode()), nil)
	}
}
