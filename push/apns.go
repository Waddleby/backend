// Package push sends generic, non-actionable approval alerts to Apple devices.
package push

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"waddleby.local/waddleby/applekey"
)

type Alert struct {
	Token, ChatID, MessageID, TopicID, Kind, PromptID string
	Expires                                           time.Time
	// Reminder is the second and last alert for an approval. It makes no sound
	// and takes the place of the first one.
	Reminder bool
}

func (a Alert) ID() string {
	if a.PromptID != "" {
		return a.PromptID
	}
	return a.MessageID
}

type Outcome int

const (
	Retry Outcome = iota
	Sent
	Unregistered
	Rejected
)

// Client belongs to a single delivery loop, reusing the HTTP/2 connection
// and the provider token between sends.
type Client struct {
	http            *http.Client
	endpoint, topic string
	key             *applekey.Key
	jwt             string
	refresh         time.Time
}

func New(team, keyID, topic, key string, sandbox bool) (*Client, error) {
	if topic == "" {
		return nil, errors.New("missing APNs topic")
	}
	signer, err := applekey.Parse(team, keyID, key)
	if err != nil {
		return nil, err
	}
	host := "https://api.push.apple.com"
	if sandbox {
		host = "https://api.sandbox.push.apple.com"
	}
	return &Client{http: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, endpoint: host, topic: topic, key: signer}, nil
}

func (c *Client) authorize(now time.Time) error {
	if now.Before(c.refresh) {
		return nil
	}
	jwt, err := c.key.Sign(nil, map[string]any{"iat": now.Unix()})
	if err != nil {
		return err
	}
	c.jwt = jwt
	c.refresh = now.Add(40 * time.Minute)
	return nil
}

func (c *Client) Send(ctx context.Context, a Alert) Outcome {
	if c.authorize(time.Now()) != nil {
		return Retry
	}
	var title, text string
	payload := map[string]any{"chatId": a.ChatID}
	if a.PromptID != "" {
		if a.Kind != "tool" || !a.Expires.After(time.Now()) {
			return Rejected
		}
		title, text = "Approval needed", "Open Waddleby to review a request from a connected app."
		if a.Reminder {
			title, text = "Still waiting for you", "A request from a connected app ends soon. Open Waddleby to review it."
		}
		payload["promptId"] = a.PromptID
		payload["topicId"] = a.TopicID
	} else {
		payload["topicId"] = a.TopicID
		payload["messageId"] = a.MessageID
		switch a.Kind {
		case "brief":
			title, text = "Morning brief", "Your updates are ready in Chat."
		case "meeting":
			title, text = "Upcoming meeting", "Open Waddleby for your meeting brief."
		case "evening":
			title, text = "Evening brief", "Your day in review and what’s coming up."
		case "question":
			title, text = "Your input is needed", "Open chat to review a question or draft."
		case "research":
			title, text = "Research ready", "Open your topic to see the findings."
		case "reminder":
			title, text = "Reminder", "Open chat for details."
		case "urgent":
			title, text = "Urgent update", "Open chat to review a time-sensitive event."
		case "code":
			title, text = "Login code arrived", "Open chat to see it."
		case "reply":
			title, text = "Your answer is here", "Open chat to read it."
		case "unanswered":
			title, text = "No answer this time", "Open chat to try again."
		case "update":
			title, text = "New update", "Open chat for details."
		default:
			return Rejected
		}
	}
	aps := map[string]any{"alert": map[string]string{"title": title, "body": text}}
	if !a.Reminder {
		aps["sound"] = "default"
	}
	expires := "0"
	if a.Kind == "urgent" {
		// Reach a phone that is offline for a moment. Focus lets it through only
		// if the app has Apple's entitlement for time-sensitive notifications.
		aps["interruption-level"] = "time-sensitive"
		expires = strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	}
	payload["aps"] = aps
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/3/device/"+a.Token, bytes.NewReader(body))
	if err != nil {
		return Rejected
	}
	req.Header.Set("authorization", "bearer "+c.jwt)
	req.Header.Set("apns-topic", c.topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", expires)
	if a.PromptID != "" {
		req.Header.Set("apns-expiration", strconv.FormatInt(a.Expires.Unix(), 10))
	}
	req.Header.Set("apns-collapse-id", a.ID())
	res, err := c.http.Do(req)
	if err != nil {
		return Retry
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	switch {
	case res.StatusCode == 200:
		return Sent
	case res.StatusCode == 410:
		return Unregistered
	case res.StatusCode >= 500 || res.StatusCode == 429:
		return Retry
	default:
		return Rejected
	}
}
