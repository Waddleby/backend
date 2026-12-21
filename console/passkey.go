package console

import (
	"bytes"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	wa "github.com/go-webauthn/webauthn/webauthn"
	"waddleby.local/waddleby/settings"
)

type passkeys struct {
	ID          []byte          `json:"id"`
	Credentials []wa.Credential `json:"credentials"`
}

func (u passkeys) WebAuthnID() []byte                   { return u.ID }
func (u passkeys) WebAuthnName() string                 { return "owner" }
func (u passkeys) WebAuthnDisplayName() string          { return "Waddleby owner" }
func (u passkeys) WebAuthnCredentials() []wa.Credential { return u.Credentials }

type ceremony struct {
	data         wa.SessionData
	until        time.Time
	registration bool
	session      string
}

// OpenEnrollment is called before serving. No reusable bootstrap credential
// exists on disk. Restarting an unclaimed server invalidates the previous code.
func (c *Console) OpenEnrollment(out io.Writer, origin string) error {
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || net.ParseIP(u.Hostname()) != nil || origin != "https://"+u.Host {
			return errors.New("web origin must be an HTTPS hostname with optional port")
		}
		c.passkey, err = wa.New(&wa.Config{RPID: u.Hostname(), RPDisplayName: "Waddleby", RPOrigins: []string{origin}, AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementRequired}})
		if err != nil {
			return err
		}
		c.origin = origin
		c.challenges = make(map[string]ceremony)
	}
	stored, err := settings.Read[verifier](c.authDir(), "password")
	if err != nil || len(stored.Hash) != 0 {
		return err
	}
	code := rand.Text()
	c.enrollment = digest(code)
	c.enrollUntil = time.Now().Add(30 * time.Minute)
	_, err = fmt.Fprintln(out, "Waddleby one-time password (expires in 30 minutes):", code)
	return err
}

func (c *Console) passkeys(w http.ResponseWriter, r *http.Request) {
	if c.passkey == nil || r.Header.Get("Origin") != c.origin {
		w.WriteHeader(403)
		return
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	owner, err := settings.Read[passkeys](c.authDir(), "passkeys")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	action := r.PathValue("action")
	register := action == "register" || action == "create"
	if (register || action == "remove") && !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	key := digest(r.Header.Get("Authorization"))
	if action == "remove" {
		if settings.Save(c.authDir(), "passkeys", passkeys{}) != nil {
			w.WriteHeader(503)
			return
		}
		clear(c.challenges)
		w.WriteHeader(204)
		return
	}
	for id, entry := range c.challenges {
		if time.Now().After(entry.until) {
			delete(c.challenges, id)
		}
	}
	if action == "login" || action == "register" {
		if len(c.challenges) >= 48 {
			w.WriteHeader(429)
			return
		}
		var options any
		var data *wa.SessionData
		if register {
			if len(owner.Credentials) >= 8 {
				w.WriteHeader(409)
				return
			}
			if len(owner.ID) == 0 {
				owner.ID = secret(32)
				if settings.Save(c.authDir(), "passkeys", owner) != nil {
					w.WriteHeader(503)
					return
				}
			}
			var exclude []protocol.CredentialDescriptor
			for _, cred := range owner.Credentials {
				exclude = append(exclude, cred.Descriptor())
			}
			options, data, err = c.passkey.BeginRegistration(owner, wa.WithExclusions(exclude))
		} else {
			if len(owner.Credentials) == 0 {
				w.WriteHeader(404)
				return
			}
			options, data, err = c.passkey.BeginLogin(owner, wa.WithUserVerification(protocol.VerificationRequired))
		}
		if err != nil {
			w.WriteHeader(503)
			return
		}
		id := rand.Text()
		c.challenges[id] = ceremony{*data, time.Now().Add(2 * time.Minute), register, key}
		_ = json.MarshalWrite(w, map[string]any{"id": id, "options": options})
		return
	}
	if action != "create" && action != "verify" {
		w.WriteHeader(404)
		return
	}
	id := r.Header.Get("X-Waddleby-Challenge")
	challenge, ok := c.challenges[id]
	delete(c.challenges, id)
	if !ok || challenge.registration != register || challenge.session != key {
		w.WriteHeader(400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	if register {
		cred, err := c.passkey.FinishRegistration(owner, challenge.data, r)
		if err != nil || len(owner.Credentials) >= 8 {
			w.WriteHeader(400)
			return
		}
		for _, existing := range owner.Credentials {
			if bytes.Equal(existing.ID, cred.ID) {
				w.WriteHeader(409)
				return
			}
		}
		owner.Credentials = append(owner.Credentials, *cred)
	} else {
		cred, err := c.passkey.FinishLogin(owner, challenge.data, r)
		if err != nil || cred.Authenticator.CloneWarning {
			w.WriteHeader(401)
			return
		}
		for i, existing := range owner.Credentials {
			if bytes.Equal(existing.ID, cred.ID) {
				owner.Credentials[i] = *cred
			}
		}
	}
	if err := settings.Save(c.authDir(), "passkeys", owner); err != nil {
		w.WriteHeader(503)
		return
	}
	if register {
		w.WriteHeader(204)
		return
	}
	c.issueSession(w)
}

func (c *Console) passkeyStatus(r *http.Request) string {
	if c.passkey == nil || !strings.EqualFold("https://"+r.Host, c.origin) {
		return ""
	}
	u, err := settings.Read[passkeys](c.authDir(), "passkeys")
	if err != nil {
		return ""
	}
	if len(u.Credentials) > 0 {
		return "registered"
	}
	return "available"
}
