package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"waddleby.local/waddleby/integration"
	"waddleby.local/waddleby/mcpclient"
	"waddleby.local/waddleby/settings"
	"waddleby.local/waddleby/turn"
)

// GitHub has no push for personal notifications. It asks clients to repeat a
// conditional request instead, which is free while nothing changed. Linear
// offers webhooks and discourages polling, so an enabled webhook is created
// for the owner. Notion lets only its own settings create one.
const (
	githubNotifications = "https://api.github.com/notifications"
	linearAPI           = "https://api.linear.app/graphql"
	linearHooks         = "linear-webhooks"
	githubInterval      = time.Minute
)

// notificationCheck is the last answer for one GitHub account. A restart asks
// once without a condition and treats the answer as the starting point.
type notificationCheck struct {
	binding, modified string
	next              time.Time
	live              bool
	fails             int
}

func (n notificationCheck) status() string {
	switch {
	case n.live:
		return "live"
	case n.fails > 0:
		return "unavailable"
	}
	return "pending"
}

// checkNotifications reports whether GitHub has something new. The answer's
// content is discarded. The permitted check reads it under its own rules.
func checkNotifications(ctx context.Context, token string, last notificationCheck, now time.Time) (notificationCheck, bool, error) {
	next := last
	next.next = now.Add(githubInterval)
	fail := func(err error) (notificationCheck, bool, error) {
		next.live, next.fails = false, min(last.fails+1, 6)
		next.next = now.Add(min(6*time.Hour, 5*time.Minute<<(next.fails-1)))
		if delay, ok := errors.AsType[turn.GatewayDelay](err); ok && delay.Until.After(next.next) {
			next.next = delay.Until
		}
		return next, false, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", githubNotifications, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "waddleby")
	if last.modified != "" {
		req.Header.Set("If-Modified-Since", last.modified)
	}
	res, err := noRedirect.Do(req)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<20))
	if seconds, err := strconv.Atoi(res.Header.Get("X-Poll-Interval")); err == nil && seconds > 60 && seconds <= 3600 {
		next.next = now.Add(time.Duration(seconds) * time.Second)
	}
	if delay, ok := mcpclient.RetryAfter(res, now); ok {
		return fail(delay)
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		next.live, next.fails = true, 0
		return next, false, nil
	case http.StatusOK:
		modified := res.Header.Get("Last-Modified")
		changed := last.modified != "" && modified != last.modified
		next.modified, next.live, next.fails = modified, true, 0
		return next, changed, nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return fail(errDenied)
	}
	return fail(mcpclient.ErrUnavailable)
}

func (c *Service) checkGitHub(ctx context.Context, now time.Time) error {
	c.mu.Lock()
	targets, err := c.targets()
	due := map[string]target{}
	kept := map[string]notificationCheck{}
	for _, t := range targets {
		if t.Service != "github" {
			continue
		}
		if p, err := c.policy(t); err != nil || !hookAllowed(t, p) {
			continue
		}
		last := c.notifications[t.ID]
		if last.binding != t.binding() {
			last = notificationCheck{binding: t.binding()}
		}
		kept[t.ID] = last
		if !last.next.After(now) {
			due[t.ID] = t
		}
	}
	c.notifications = kept
	c.mu.Unlock()
	if err != nil {
		return err
	}
	for id, t := range due {
		last := kept[id]
		next, changed, err := checkNotifications(ctx, t.Token, last, now)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && last.fails == 0 {
			slog.Warn("GitHub events unavailable, regular checks remain active", "reason", "check that the token is classic and has the notifications scope")
		}
		if changed {
			queue, ok := c.Store.(changeQueue)
			if !ok || queue.SourceChanged(ctx, id, "mcp:"+t.Entry.GrantID) != nil {
				// Ask again with the old condition, so the change is not lost.
				next.modified = last.modified
			}
		}
		c.mu.Lock()
		if c.notifications[id].binding == t.binding() {
			c.notifications[id] = next
		}
		c.mu.Unlock()
	}
	return nil
}

// linearHook remembers a webhook this server created, so it can be removed.
// The ID and secret are chosen here and saved first. Repeating a request
// after a lost answer cannot create a second webhook.
type linearHook struct {
	Binding string    `json:"binding"`
	Key     string    `json:"key"`
	ID      string    `json:"id"`
	Secret  string    `json:"secret"`
	Active  bool      `json:"active,omitzero"`
	Refused bool      `json:"refused,omitzero"`
	Retry   time.Time `json:"retry,omitzero"`
}

func linearCall(ctx context.Context, token, query string, variables map[string]any, field string) error {
	data, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", linearAPI, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token) // Personal keys take no scheme.
	res, err := noRedirect.Do(req)
	if err != nil {
		return mcpclient.TransportError(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
		return mcpclient.ErrUnavailable
	}
	var out struct {
		Data map[string]struct {
			Success bool `json:"success"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &out) != nil || !out.Data[field].Success {
		return errDenied
	}
	return nil
}

func createLinearHook(ctx context.Context, token, address string, h linearHook) error {
	return linearCall(ctx, token, `mutation($input:WebhookCreateInput!){webhookCreate(input:$input){success}}`, map[string]any{"input": map[string]any{
		"id": h.ID, "url": address, "secret": h.Secret, "label": "Waddleby", "allPublicTeams": true, "resourceTypes": []string{"Issue", "Comment"},
	}}, "webhookCreate")
}

func deleteLinearHook(ctx context.Context, token string, h linearHook) error {
	return linearCall(ctx, token, `mutation($id:String!){webhookDelete(id:$id){success}}`, map[string]any{"id": h.ID}, "webhookDelete")
}

func (c *Service) saveLinearHook(id string, h *linearHook) error {
	hooks, err := settings.Read[map[string]linearHook](c.policyDir(), linearHooks)
	if err != nil {
		return err
	}
	hooks = maps.Clone(hooks)
	if hooks == nil {
		hooks = map[string]linearHook{}
	}
	if h == nil {
		delete(hooks, id)
	} else {
		hooks[id] = *h
	}
	return settings.Save(c.policyDir(), linearHooks, hooks)
}

// syncLinear follows the owner's webhook switch. Turning it on is the consent
// to create one webhook. A key without admin rights is refused, and the
// owner can still add the webhook by hand.
func (c *Service) syncLinear(ctx context.Context, now time.Time) error {
	jobs, err := c.linearJobs(now)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.create {
			err = createLinearHook(ctx, j.target.Token, c.callbackBase()+"/v1/hooks/"+url.PathEscape(j.target.ID)+"/"+j.hook.Key, j.hook)
		} else {
			err = deleteLinearHook(ctx, j.target.Token, j.hook)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.settleLinear(j.target, j.hook, j.create, err, now); err != nil {
			return err
		}
	}
	return nil
}

type linearJob struct {
	target target
	hook   linearHook
	create bool
}

func (c *Service) linearJobs(now time.Time) ([]linearJob, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hooks, err := settings.Read[map[string]linearHook](c.policyDir(), linearHooks)
	if err != nil {
		return nil, err
	}
	targets, err := c.targets()
	if err != nil {
		return nil, err
	}
	var jobs []linearJob
	for _, t := range targets {
		if t.Service != "linear" {
			continue
		}
		p, err := c.policy(t)
		if err != nil {
			continue
		}
		h, known := hooks[t.ID]
		known = known && h.Binding == t.binding()
		wanted := p.Hook != "" && hookAllowed(t, p)
		switch {
		case known && (!wanted || h.Key != p.Hook || h.Active && p.SigningKey != h.Secret):
			// Also remove one whose creation was never confirmed.
			if h.Refused {
				if err := c.saveLinearHook(t.ID, nil); err != nil {
					return nil, err
				}
			} else if !h.Retry.After(now) {
				jobs = append(jobs, linearJob{t, h, false})
			}
		case wanted && p.SigningKey == "" && c.callbackBase() != "":
			if !known {
				h = linearHook{Binding: t.binding(), Key: p.Hook, ID: integration.NewID(), Secret: rand.Text()}
				if err := c.saveLinearHook(t.ID, &h); err != nil {
					return nil, err
				}
			}
			if !h.Retry.After(now) {
				jobs = append(jobs, linearJob{t, h, true})
			}
		}
	}
	return jobs, nil
}

func (c *Service) settleLinear(t target, h linearHook, created bool, result error, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if result != nil && !errors.Is(result, errDenied) {
		h.Retry = now.Add(5 * time.Minute)
		return c.saveLinearHook(t.ID, &h)
	}
	if !created {
		return c.saveLinearHook(t.ID, nil)
	}
	if result != nil {
		slog.Warn("Linear refused to create the webhook, add it by hand or use an admin's key")
		h.Refused, h.Retry = true, now.Add(24*time.Hour)
		return c.saveLinearHook(t.ID, &h)
	}
	h.Active, h.Refused, h.Retry = true, false, time.Time{}
	if err := c.saveLinearHook(t.ID, &h); err != nil {
		return err
	}
	current, p, err := c.lookup(t.ID)
	if err != nil || current.binding() != t.binding() || p.Hook != h.Key || p.SigningKey != "" {
		return nil // The next pass removes what is no longer wanted.
	}
	p.SigningKey = h.Secret
	return settings.Save(c.policyDir(), "permissions-"+t.ID, p)
}

// ServeWorkEvents watches GitHub and keeps Linear's webhook in line with the
// owner's switch until the gateway stops.
func (c *Service) ServeWorkEvents(ctx context.Context) error {
	for ctx.Err() == nil {
		scan, cancel := context.WithTimeout(ctx, 40*time.Second)
		if err := errors.Join(c.checkGitHub(scan, time.Now()), c.syncLinear(scan, time.Now())); err != nil && ctx.Err() == nil {
			slog.Warn("GitHub and Linear event check incomplete, regular checks remain active")
		}
		cancel()
		select {
		case <-ctx.Done():
		case <-time.After(15 * time.Second):
		}
	}
	return nil
}
