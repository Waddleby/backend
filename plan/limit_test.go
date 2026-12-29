package plan_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"waddleby.local/waddleby/evals"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/plan"
)

// ChatGPT reports a limit of the app and one of the plan with the same code,
// as HTTP 429 or within a stream. The live assistant uses the same limit, so
// the first one must stop every role, without another try.
func TestUsageLimitStopsEveryRole(t *testing.T) {
	const code = "subscription_sharing_usage_limit_exceeded"
	for name, refuse := range map[string]func(http.ResponseWriter){
		"HTTP 429": func(w http.ResponseWriter) {
			w.WriteHeader(429)
			_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"type":"invalid_request_error"}}`, code)
		},
		"in a stream": func(w http.ResponseWriter) {
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":%q}}}\n\n", code)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests, refused atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Upgrade") != "" {
					w.WriteHeader(403)
					return
				}
				body, _ := io.ReadAll(r.Body)
				time.Sleep(5 * time.Millisecond)
				if requests.Add(1) > 6 {
					refused.Add(1)
					refuse(w)
					return
				}
				model := "gpt-6-luna"
				for _, m := range []string{"gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.1-terra"} {
					if strings.Contains(string(body), `"model":"`+m+`"`) {
						model = m
					}
				}
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"model\":%q,\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"yes\"}]}],\"usage\":{\"input_tokens\":100,\"output_tokens\":10,\"total_tokens\":110}}}\n\n", model)
			}))
			defer srv.Close()
			restore, err := plan.Redirect(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			home, account := t.TempDir(), t.TempDir()
			if err := os.Chmod(account, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := plan.SignedIn(account); err != nil {
				t.Fatal(err)
			}
			write := func(path, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(home, "settings.json"), fmt.Sprintf(`{"planDir":%q,"parallel":4,"parallelPerSetting":2,"connectionsPerMinute":1000,"turns":1000,"credits":1000}`, account))
			skills, err := inference.LoadSkills("")
			if err != nil {
				t.Fatal(err)
			}
			role := func(setting, mode string) *evals.Comparison {
				for i := range 4 {
					write(filepath.Join(home, "sets", setting, fmt.Sprintf("%s%d.json", setting, i)), fmt.Sprintf(`{"id":"%s%d","purpose":"Test","mode":%q,"stage":0,"owner":"{\"n\":%d}","replay":{"reply":"yes"},"want":{"proposals":[],"reply":"yes"}}`, setting, i, mode, i))
				}
				m := &evals.Comparison{Home: home, Setting: setting, Parallel: 2, Skills: skills, Out: io.Discard}
				if err := m.Open(); err != nil {
					t.Fatal(err)
				}
				if err := m.Freeze(t.Context(), 0, ""); err != nil {
					t.Fatal(err)
				}
				return m
			}
			owl, lark := role("owl", "preferences"), role("lark", "brief")
			ended := make(chan error, 2)
			for _, m := range []*evals.Comparison{owl, lark} {
				go func() { ended <- m.Run(t.Context(), 0) }()
			}
			for range 2 {
				if err := <-ended; err == nil {
					t.Error("a role went on after the limit")
				}
			}
			// Turns that already ran meet the limit too, each of them once.
			if n := refused.Load(); n < 1 || n > 4 {
				t.Errorf("%d requests met the limit", n)
			}
			note, err := os.ReadFile(filepath.Join(home, "shared", "STOP"))
			if err != nil || !strings.Contains(string(note), code) || !strings.HasPrefix(string(note), time.Now().Format("2006-01-02T15")) {
				t.Errorf("stop note %q, %v", note, err)
			}
			before := requests.Load()
			if err := owl.Run(t.Context(), 0); err == nil || requests.Load() != before {
				t.Errorf("a new run sent %d requests: %v", requests.Load()-before, err)
			}
		})
	}
}
