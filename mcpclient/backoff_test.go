package mcpclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

func TestProviderDelay(t *testing.T) {
	deadline := time.Now().UTC().Truncate(time.Second).Add(15 * time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", deadline.Format(http.TimeFormat))
		http.Error(w, "private provider error", http.StatusTooManyRequests)
	}))
	defer server.Close()
	_, err := Connect(t.Context(), server.URL, "", nil, nil)
	d, ok := errors.AsType[turn.GatewayDelay](err)
	if !ok || !d.Until.Equal(deadline) {
		t.Fatal(err)
	}
	res := &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": []string{"600"}}}
	delay, ok := RetryAfter(res, deadline)
	if !ok || delay.Until.Sub(deadline) != 10*time.Minute {
		t.Fatal(delay)
	}
	res.Header.Set("Retry-After", "invalid")
	if _, ok := RetryAfter(res, deadline); ok {
		t.Fatal("invalid delay")
	}
}
