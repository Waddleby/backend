package gateway

import (
	"context"
	"net/url"
	"time"
)

type accountAddress struct {
	value string
	retry time.Time
}

// address reads which Google account a grant belongs to and nothing else.
// Each product answers within the scope it already has. Products without
// such a read have no address.
func (g googleReader) address(ctx context.Context, service string) (string, error) {
	var out struct {
		Mail string `json:"emailAddress"`
		ID   string `json:"id"`
		User struct {
			Mail string `json:"emailAddress"`
		} `json:"user"`
	}
	var err error
	switch service {
	case "gmail":
		err = g.get(ctx, "profile", url.Values{"fields": {"emailAddress"}}, &out)
	case "calendar":
		// The primary calendar is named after its account.
		err = g.read(ctx, calendarBase+"users/me/calendarList/primary", url.Values{"fields": {"id"}}, &out)
	case "drive":
		err = g.read(ctx, driveBase+"about", url.Values{"fields": {"user(emailAddress)"}}, &out)
	}
	found := out.Mail + out.ID + out.User.Mail
	if err != nil || len(found) > 320 || !mailAddress(found) {
		return "", err
	}
	return found, nil
}

// learnAddress runs after a successful scheduled check. Signing in again is
// not needed. A failure only leaves the account unnamed, so it never fails the
// check and waits an hour before the next attempt.
func (c *Service) learnAddress(ctx context.Context, t target, p policy) {
	key := t.Entry.GrantID
	if key == "" || t.Service != "gmail" && t.Service != "calendar" && t.Service != "drive" {
		return
	}
	c.mu.Lock()
	known := c.addresses[key]
	if known.value != "" || time.Now().Before(known.retry) {
		c.mu.Unlock()
		return
	}
	if c.addresses == nil {
		c.addresses = map[string]accountAddress{}
	}
	c.addresses[key] = accountAddress{retry: time.Now().Add(time.Hour)}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	token, err := c.accountToken(ctx, t)
	if err != nil {
		return
	}
	reader := googleReader{token: token, current: func() bool { return ctx.Err() == nil && c.current(t, p.Rev) }}
	value, err := reader.address(ctx, t.Service)
	if err != nil || value == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addresses[key] = accountAddress{value: value}
}
