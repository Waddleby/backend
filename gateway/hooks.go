package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"time"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/turn"
)

type hookChallenge struct {
	token string
	until time.Time
}

func hookAllowed(t target, p policy) bool {
	if !p.Automation || t.Entry.GrantID == "" {
		return false
	}
	var tool string
	switch t.Service {
	case "github", "linear":
		if !p.Poll {
			return false
		}
		tool = turn.PollTool(t.Service)
	case "notion":
		tool = "notion-fetch"
	default:
		return false
	}
	_, ok := permitted(t, p, turn.ToolQuery{Tool: tool}, true)
	return ok
}

func (c *Service) configureHook(t target, p *policy, in gatewayEdit) error {
	enable := p.Hook != ""
	if in.Webhook != nil {
		enable = *in.Webhook
	}
	if !enable || !hookAllowed(t, *p) {
		if in.Secret != "" || enable && in.Webhook != nil {
			return errDenied
		}
		delete(c.challengesByHook, p.Hook)
		p.Hook, p.SigningKey = "", ""
		return nil
	}
	if p.Hook == "" {
		p.Hook = rand.Text()
	}
	if in.Secret != "" {
		if !validSigningKey(in.Secret) {
			return errDenied
		}
		if t.Service == "notion" {
			challenge := c.challengesByHook[p.Hook]
			if !challenge.until.After(time.Now()) || !hmac.Equal([]byte(in.Secret), []byte(challenge.token)) {
				return errDenied
			}
		}
		// Reject shared secrets, including across two workspaces of one provider.
		targets, err := c.targets()
		if err != nil {
			return err
		}
		for _, other := range targets {
			if other.ID == t.ID {
				continue
			}
			op, err := c.policy(other)
			if err != nil {
				return err
			}
			if op.SigningKey == in.Secret {
				return errDenied
			}
		}
		p.SigningKey = in.Secret
		delete(c.challengesByHook, p.Hook)
	}

	return nil
}

func validSigningKey(key string) bool {
	return len(key) >= 16 && len(key) <= 256 && strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

// A Notion challenge is unsigned. Only the authenticated owner can promote a
// pending token after comparing it with Notion's verification screen.
func (c *Service) showChallenge(w http.ResponseWriter, in gatewayEdit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, p, err := c.lookup(in.ID)
	challenge := c.challengesByHook[p.Hook]
	if err != nil || p.Rev != in.Rev || t.Service != "notion" || !hookAllowed(t, p) || p.SigningKey != "" || !challenge.until.After(time.Now()) {
		w.WriteHeader(409)
		return
	}
	_ = json.MarshalWrite(w, map[string]string{"state": "verification", "verificationToken": challenge.token})
}

func verifiedDelivery(r *http.Request, service, key string, body []byte) bool {
	header, prefix := "X-Hub-Signature-256", "sha256="
	switch service {
	case "linear":
		header, prefix = "Linear-Signature", ""
	case "notion":
		header = "X-Notion-Signature"
	}
	raw, ok := strings.CutPrefix(r.Header.Get(header), prefix)
	if !ok || len(r.Header.Values(header)) != 1 || len(raw) != sha256.Size*2 || key == "" {
		return false
	}
	sig, err := hex.DecodeString(raw)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	return err == nil && hmac.Equal(mac.Sum(nil), sig)
}

func (c *Service) webhook(w http.ResponseWriter, r *http.Request) {
	id, key := r.PathValue("id"), r.PathValue("key")
	if len(id) > 64 || len(key) != 26 || r.URL.RawQuery != "" {
		w.WriteHeader(404)
		return
	}
	c.mu.Lock()
	t, p, err := c.lookup(id)
	c.mu.Unlock()
	if err == nil && googleService(t.Service) {
		c.googleHook(w, r, id, key)
		return
	}
	if err != nil || p.Hook != key || !hookAllowed(t, p) {
		w.WriteHeader(404)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	now := time.Now()
	if t.Service == "notion" && p.SigningKey == "" {
		var challenge struct {
			Token string `json:"verification_token"`
		}
		if json.Unmarshal(body, &challenge, json.RejectUnknownMembers(true)) != nil || !strings.HasPrefix(challenge.Token, "secret_") || !validSigningKey(challenge.Token) {
			w.WriteHeader(403)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.challengesByHook == nil {
			c.challengesByHook = map[string]hookChallenge{}
		}
		for k, v := range c.challengesByHook {
			if !v.until.After(now) {
				delete(c.challengesByHook, k)
			}
		}
		if _, exists := c.challengesByHook[key]; !exists {
			c.challengesByHook[key] = hookChallenge{challenge.Token, now.Add(10 * time.Minute)}
		}
		w.WriteHeader(200)
		return
	}
	if !verifiedDelivery(r, t.Service, p.SigningKey, body) {
		w.WriteHeader(403)
		return
	}
	var event struct {
		ID        string    `json:"id"`
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Sent      int64     `json:"webhookTimestamp"`
		Entity    struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"entity"`
		Repo jsontext.Value `json:"repository"`
	}
	if json.Unmarshal(body, &event) != nil {
		w.WriteHeader(400)
		return
	}
	sum := sha256.Sum256(body)
	delivery := hex.EncodeToString(sum[:])
	switch t.Service {
	case "github":
		if r.Header.Get("X-GitHub-Event") == "ping" || len(event.Repo) == 0 {
			w.WriteHeader(200)
			return
		}
	case "linear":
		if delta := now.Sub(time.UnixMilli(event.Sent)); delta > time.Minute || delta < -time.Minute {
			w.WriteHeader(403)
			return
		}
		if event.Type != "Issue" && event.Type != "Comment" {
			w.WriteHeader(200)
			return
		}
	case "notion":
		if !integration.ValidID(event.ID) || !integration.ValidID(event.Entity.ID) || event.Timestamp.Before(now.Add(-24*time.Hour)) || event.Timestamp.After(now.Add(5*time.Minute)) {
			w.WriteHeader(400)
			return
		}
		switch event.Type {
		case "page.created", "page.properties_updated", "page.content_updated", "page.moved", "page.deleted", "page.undeleted", "database.created", "database.content_updated", "database.schema_updated", "database.deleted", "data_source.created", "data_source.content_updated", "data_source.schema_updated", "data_source.deleted", "comment.created", "comment.updated", "comment.deleted":
		default:
			w.WriteHeader(200)
			return
		}
		delivery = event.ID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	c.grants.RLock()
	defer c.grants.RUnlock()
	c.mu.Lock()
	current, policy, e := c.lookup(id)
	c.mu.Unlock()
	if e != nil || current.binding() != t.binding() || policy.Rev != p.Rev || policy.Hook != key || !hookAllowed(current, policy) {
		w.WriteHeader(403)
		return
	}
	a := connector.Account{ID: id, User: "mcp:" + t.Entry.GrantID, Label: t.Name}
	if err := c.Store.Webhook(ctx, a, delivery, event.Type, event.Entity.ID, connector.Origin{}, event.Timestamp); err != nil {
		w.WriteHeader(503)
		return
	}
	w.WriteHeader(200)
}
