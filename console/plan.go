package console

import (
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
)

const planCallback = "/auth/callback"

func (c *Console) planLogin(w http.ResponseWriter, r *http.Request) {
	if !c.authorized(r, false) {
		w.WriteHeader(401)
		return
	}
	if c.Plan == nil {
		w.WriteHeader(503)
		return
	}
	if r.Method == http.MethodGet {
		reply := struct {
			Status string         `json:"status"`
			Models jsontext.Value `json:"models,omitempty"`
		}{Status: c.Plan(r.Context(), "status")}
		if reply.Status == "connected" {
			// An older agent or an unreachable provider gives no list. The
			// sign-in itself still works.
			if list := jsontext.Value(c.Plan(r.Context(), "models")); list.Kind() == '[' && list.IsValid() {
				reply.Models = list
			}
		}
		_ = json.MarshalWrite(w, reply)
		return
	}
	host := url.URL{Host: r.Host}
	if r.TLS != nil || host.Hostname() != "127.0.0.1" {
		w.WriteHeader(421)
		return
	}
	link := c.Plan(r.Context(), "start http://"+r.Host+planCallback)
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.Query().Get("state") == "" {
		w.WriteHeader(503)
		return
	}
	browser := rand.Text()
	http.SetCookie(w, &http.Cookie{Name: "wb_plan", Value: browser, Path: planCallback, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	c.loginMu.Lock()
	c.planState = u.Query().Get("state") + "|" + browser + "|" + r.Host
	c.loginMu.Unlock()
	_ = json.MarshalWrite(w, map[string]string{"url": link})
}

func (c *Console) finishPlan(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("wb_plan")
	if err != nil || len(r.URL.RawQuery) > 7600 || c.Plan == nil {
		w.WriteHeader(400)
		return
	}
	c.loginMu.Lock()
	ok := c.planState == strings.Join([]string{r.URL.Query().Get("state"), cookie.Value, r.Host}, "|")
	if ok {
		c.planState = ""
	}
	c.loginMu.Unlock()
	if !ok {
		w.WriteHeader(400)
		return
	}
	if c.Plan(r.Context(), "finish "+r.URL.RawQuery) != "connected" {
		http.Error(w, "Sign-in was cancelled or expired. Return to Waddleby and try again.", 400)
		return
	}
	// What waited for this sign-in need not wait for the next try.
	if err := c.Store.AskAgain(r.Context()); err != nil {
		slog.Warn("the worker asks ChatGPT again within the hour")
	}
	_, _ = w.Write([]byte("ChatGPT connected. Return to Waddleby to continue."))
}
