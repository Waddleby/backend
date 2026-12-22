package daily

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"time"
)

var client = &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Endpoints are selected by adapters, never by user input. Raw errors may
// contain coordinates or API keys and must not cross the gateway boundary.
func fetch(ctx context.Context, endpoint string, q url.Values, header string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("User-Agent", "Waddleby/1 (+https://waddleby.app)")
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	return request(req)
}
func request(req *http.Request) ([]byte, error) {
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return nil, ErrUnavailable
	}
	const limit = 3 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit {
		return nil, ErrUnavailable
	}
	return b, nil
}
func get(ctx context.Context, endpoint string, params url.Values, header string, v any) error {
	b, e := fetch(ctx, endpoint, params, header)
	if e != nil {
		return e
	}
	if json.Unmarshal(b, v) != nil {
		return ErrUnavailable
	}
	return nil
}
