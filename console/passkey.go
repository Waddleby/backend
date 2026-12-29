package console

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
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

// passkeyInfo describes a stored passkey without exposing its credential.
type passkeyInfo struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Added time.Time `json:"added,omitzero"`
}

// passkeyDates is a separate record because earlier versions refuse a
// credential file with unknown fields. A rollback must keep sign-in working.
const passkeyDates = "passkey-dates"

// Where a passkey is kept, by the identifier its provider registers with.
// Source: github.com/passkeydeveloper/passkey-authenticator-aaguids.
var passkeyProviders = map[string]string{
	"fbfc3007154e4ecc8c0b6e020557d7bd": "iCloud Keychain",
	"dd4ec289e01d41c9bb8970fa845d4bf2": "iCloud Keychain",
	"ea9b8d664d011d213ce4b6b48cb575d4": "Google Password Manager",
	"adce000235bcc60a648b0b25f1f05503": "Chrome on Mac",
	"08987058cadc4b81b6e130de50dcbe96": "Windows Hello",
	"9ddd1817af5a4672a2b93e3dd95000a9": "Windows Hello",
	"6028b017b1d44c02b4b3afcdafc96bb2": "Windows Hello",
	"bada5566a7aa401fbd9645619a55120d": "1Password",
	"d548826e79b4db40a3d811116f7e8349": "Bitwarden",
	"531126d6e717415c93203d9aa6981239": "Dashlane",
	"50726f746f6e5061737350726f746f6e": "Proton Pass",
	"fdb141b25d84443e8a354698c205a502": "KeePassXC",
}

func passkeyID(cred wa.Credential) string { return digest(string(cred.ID)) }

func (c *Console) listPasskeys(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	owner, err := settings.Read[passkeys](c.authDir(), "passkeys")
	if err != nil {
		w.WriteHeader(503)
		return
	}
	// A missing date is cosmetic. Still list the passkey so it can be removed.
	dates, _ := settings.Read[map[string]time.Time](c.authDir(), passkeyDates)
	list := make([]passkeyInfo, 0, len(owner.Credentials))
	for _, cred := range owner.Credentials {
		id := passkeyID(cred)
		name := cmp.Or(passkeyProviders[hex.EncodeToString(cred.Authenticator.AAGUID)], "Passkey")
		list = append(list, passkeyInfo{id, name, dates[id]})
	}
	_ = json.MarshalWrite(w, list)
}

// saveDates keeps one date per stored passkey. It runs after the credentials
// are saved, so a failure loses only the date.
func (c *Console) saveDates(owner passkeys, added string) {
	old, _ := settings.Read[map[string]time.Time](c.authDir(), passkeyDates)
	dates := map[string]time.Time{}
	for _, cred := range owner.Credentials {
		id := passkeyID(cred)
		if at, ok := old[id]; ok {
			dates[id] = at
		} else if id == added {
			dates[id] = time.Now().UTC()
		}
	}
	_ = settings.Save(c.authDir(), passkeyDates, dates)
}

type ceremony struct {
	data         wa.SessionData
	until        time.Time
	registration bool
	session      string
}

// OpenEnrollment is called before serving. No reusable bootstrap credential
// exists on disk. Restarting an unclaimed server invalidates the previous code.
func (c *Console) OpenEnrollment(out io.Writer, origin string) error {
	// A loopback address is only for OAuth callbacks. It has no passkeys.
	if u, err := url.Parse(origin); origin != "" && (err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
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
	if (register || action == "remove" || action == "revoke") && !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	key := digest(r.Header.Get("Authorization"))
	if action == "remove" {
		if settings.Save(c.authDir(), "passkeys", passkeys{}) != nil {
			w.WriteHeader(503)
			return
		}
		c.saveDates(passkeys{}, "")
		clear(c.challenges)
		w.WriteHeader(204)
		return
	}
	if action == "revoke" {
		var input struct {
			ID string `json:"id"`
		}
		if !decode(w, r, &input) {
			return
		}
		i := slices.IndexFunc(owner.Credentials, func(cred wa.Credential) bool { return passkeyID(cred) == input.ID })
		if i == -1 {
			w.WriteHeader(404)
			return
		}
		owner.Credentials = slices.Delete(owner.Credentials, i, i+1)
		if settings.Save(c.authDir(), "passkeys", owner) != nil {
			w.WriteHeader(503)
			return
		}
		c.saveDates(owner, "")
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
		c.saveDates(owner, passkeyID(owner.Credentials[len(owner.Credentials)-1]))
		w.WriteHeader(204)
		return
	}
	c.issueSession(w, r)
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
