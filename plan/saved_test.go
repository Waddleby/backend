package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

type redirect struct{ to *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.to.Scheme, r.to.Host
	return http.DefaultTransport.RoundTrip(req)
}

func quickTurn(use string, seen func(inference.Exchange)) (turn.Request, inference.Options) {
	r := inference.LookUpRequest(turn.Request{}, "When does the pool open?")
	return r, inference.Options{Use: &inference.Preference{Model: use, Effort: "low"}, Observed: seen,
		Web: func(action, value string) string { return action + " " + value }}
}

// Several processes share one sign-in whose access has expired. The refresh
// token works once, so only one of them may use it.
func TestOneSignInForSeveralProcesses(t *testing.T) {
	if to := os.Getenv("PLAN_CHILD"); to != "" {
		u, err := url.Parse(to)
		if err != nil {
			t.Fatal(err)
		}
		client.Transport = redirect{u}
		p := New(os.Getenv("PLAN_CHILD_DIR"))
		defer p.Close()
		for range 3 {
			var requests []inference.Exchange
			r, o := quickTurn("gpt-6-luna", func(x inference.Exchange) { requests = append(requests, x) })
			a, err := p.Run(t.Context(), r, nil, nil, o)
			if err != nil || !strings.Contains(a.Final, "https://example.org/pool") {
				t.Fatal(a.Final, err)
			}
			if len(requests) != 2 || len(requests[0].Calls) != 1 || requests[1].Cached != 40 || a.Metrics.Tokens != 220 {
				t.Errorf("requests %+v, metrics %+v", requests, a.Metrics)
			}
		}
		return
	}
	var refreshes, answers atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/oauth/token") {
			n := refreshes.Add(1)
			if r.FormValue("refresh_token") != fmt.Sprintf("refresh-%d", n) {
				http.Error(w, "{}", 400)
				return
			}
			time.Sleep(50 * time.Millisecond)
			_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","refresh_token":"refresh-%d","scope":"%s","expires_in":3600}`, n+1, n+1, permission)
			return
		}
		if r.Header.Get("Upgrade") != "" {
			w.WriteHeader(403) // The turn goes on over HTTP.
			return
		}
		if r.Header.Get("Authorization") != "Bearer access-2" {
			http.Error(w, "{}", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		output := `{"type":"function_call","name":"search_web","call_id":"c1","arguments":"{\"query\":\"pool hours\"}"}`
		if strings.Contains(string(body), "function_call_output") {
			if !strings.Contains(string(body), "search pool hours") {
				t.Error("the saved page did not reach the model")
			}
			output = `{"type":"message","content":[{"type":"output_text","text":"It opens at nine.\nhttps://example.org/pool"}]}`
		}
		answers.Add(1)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"model\":\"gpt-6-luna\",\"output\":[%s],\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"total_tokens\":110,\"input_tokens_details\":{\"cached_tokens\":40}}}}\n\n", output)
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := connection{Host: "h", ClientID: "c", Subject: "s", Until: time.Now(), Token: grant{Access: "access-1", Refresh: "refresh-1", Scope: permission}}
	if err := save(filepath.Join(dir, "connection.json"), old); err != nil {
		t.Fatal(err)
	}
	var children []*exec.Cmd
	for range 5 {
		c := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOneSignInForSeveralProcesses$")
		c.Env = append(os.Environ(), "PLAN_CHILD="+srv.URL, "PLAN_CHILD_DIR="+dir)
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, c)
	}
	for _, c := range children {
		if err := c.Wait(); err != nil {
			t.Error(err)
		}
	}
	if refreshes.Load() != 1 || answers.Load() != 30 {
		t.Errorf("%d refreshes, %d answers", refreshes.Load(), answers.Load())
	}
}

// The plan's own limit must be told apart from a short wait.
func TestRefusalKeepsItsReason(t *testing.T) {
	var seen inference.Exchange
	send := observed(func(context.Context, obj, func(string) error) (response, error) {
		return response{}, problem{Code: "subscription_sharing_usage_limit_exceeded"}.fail(429, nil)
	}, true, func(x inference.Exchange) { seen = x })
	_, err := send(t.Context(), obj{}, nil)
	status, code, ok := Refused(err)
	if !ok || status != 429 || code != "subscription_sharing_usage_limit_exceeded" || seen.Error != code || Disconnected(err) {
		t.Error(status, code, seen)
	}
	if _, err := json.Marshal(seen); err != nil {
		t.Error(err)
	}
}
