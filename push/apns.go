// Package push sends generic, non-actionable approval alerts to Apple devices.
package push

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

type Alert struct {
	Token, RequestID, ChatID, MessageID, TopicID, Kind, ReviewID string
	Expires                                                      time.Time
}

func (a Alert) ID() string {
	if a.ReviewID != "" {
		return a.ReviewID
	}
	if a.RequestID != "" {
		return a.RequestID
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
	http                         *http.Client
	endpoint, topic, team, keyID string
	key                          *ecdsa.PrivateKey
	jwt                          string
	refresh                      time.Time
}

func New(team, keyID, topic, key string, sandbox bool) (*Client, error) {
	block, _ := pem.Decode([]byte(key))
	if team == "" || keyID == "" || topic == "" || block == nil {
		return nil, errors.New("missing APNs configuration or private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	k, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || k.Curve != elliptic.P256() {
		return nil, errors.New("expected APNs P-256 signing key")
	}
	host := "https://api.push.apple.com"
	if sandbox {
		host = "https://api.sandbox.push.apple.com"
	}
	return &Client{http: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, endpoint: host, topic: topic, team: team, keyID: keyID, key: k}, nil
}

func (c *Client) authorize(now time.Time) error {
	if now.Before(c.refresh) {
		return nil
	}
	enc := base64.RawURLEncoding.EncodeToString
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": c.keyID})
	claims, _ := json.Marshal(map[string]any{"iss": c.team, "iat": now.Unix()})
	message := enc(header) + "." + enc(claims)
	digest := sha256.Sum256([]byte(message))
	r, s, err := ecdsa.Sign(rand.Reader, c.key, digest[:])
	if err != nil {
		return err
	}
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	c.jwt = message + "." + enc(sig[:])
	c.refresh = now.Add(40 * time.Minute)
	return nil
}

func (c *Client) Send(ctx context.Context, a Alert) Outcome {
	if c.authorize(time.Now()) != nil {
		return Retry
	}
	title, text := "Approval needed", "Open chat to review an external action."
	payload := map[string]any{"chatId": a.ChatID}
	if a.ReviewID != "" {
		if a.Kind != "tool" || !a.Expires.After(time.Now()) {
			return Rejected
		}
		title, text = "Approval needed", "Open Waddleby to review a request from a connected app."
		payload["reviewId"] = a.ReviewID
		payload["topicId"] = a.TopicID
	} else if a.RequestID != "" {
		payload["requestId"] = a.RequestID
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
		case "update":
			title, text = "New update", "Open chat for details."
		default:
			return Rejected
		}
	}
	payload["aps"] = map[string]any{"alert": map[string]string{"title": title, "body": text}, "sound": "default"}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/3/device/"+a.Token, bytes.NewReader(body))
	if err != nil {
		return Rejected
	}
	req.Header.Set("authorization", "bearer "+c.jwt)
	req.Header.Set("apns-topic", c.topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("apns-expiration", "0")
	if a.ReviewID != "" {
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
