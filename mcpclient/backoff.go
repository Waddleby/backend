package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"waddleby.local/waddleby/turn"
)

// The SDK wraps HTTP errors. Capture Retry-After on both discovery and
// tool requests without forwarding provider headers or error bodies.
var ErrAccessDenied = errors.New("provider denied access")
var ErrServiceDisabled = fmt.Errorf("%w: Google API disabled", ErrAccessDenied)
var ErrSignIn = errors.New("provider sign-in required")

type trackedTransport struct {
	status atomic.Int32
	auth
	header http.Header
	until  atomic.Int64
}

func (t *trackedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.header) > 0 {
		r = r.Clone(r.Context())
		maps.Copy(r.Header, t.header)
	}
	credential := t.auth
	res, err := credential.RoundTrip(r)
	if res != nil {
		t.status.Store(int32(res.StatusCode))
		if d, ok := RetryAfter(res, time.Now()); ok {
			t.until.Store(d.Until.UnixMilli())
		}
	}
	return res, err
}

// TransportError keeps timeout and cancellation signals without propagating
// wrapped URLs, provider messages or credentials into gateway diagnostics.
func TransportError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return ErrUnavailable
	}
}

func (t *trackedTransport) unavailable(err error) error {
	if when := t.until.Load(); when != 0 {
		return turn.GatewayDelay{Until: time.UnixMilli(when)}
	}
	switch t.status.Load() {
	case http.StatusUnauthorized:
		return ErrSignIn
	case http.StatusForbidden:
		return ErrAccessDenied
	}
	return TransportError(err)
}
func RetryAfter(res *http.Response, now time.Time) (turn.GatewayDelay, bool) {
	if res == nil || res.StatusCode != 429 && res.StatusCode != 503 {
		return turn.GatewayDelay{}, false
	}
	raw := strings.TrimSpace(res.Header.Get("Retry-After"))
	at, _ := http.ParseTime(raw)
	if seconds, err := strconv.ParseUint(raw, 10, 31); err == nil {
		at = now.Add(time.Duration(seconds) * time.Second)
	}
	return turn.GatewayDelay{Until: at}, at.After(now)
}
