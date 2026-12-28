package triage

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const fixtureKey = "fixture-private-key"

// One fake server stands in for hosted providers and local runtimes. Whatever
// it does, the call stays at the chosen endpoint and errors never show the key.
func TestChatModel(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = failingTransport{errors.New("left the chosen endpoint")}

	reply := func(content, usage string) string {
		raw, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		return `{"choices":[{"message":{"content":` + string(raw) + `}}]` + usage + `}`
	}
	const valid = `{"votes":{"event_0":"digest","event_1":"wake"}}`
	usage := `,"usage":{"prompt_tokens":100,"completion_tokens":20}`
	for name, tc := range map[string]struct {
		status   []int // Before the reply below, one per request.
		header   string
		reply    string
		requests int
		tokens   int
		problem  string
	}{
		"standard":           {reply: reply(valid, usage), requests: 1, tokens: 120},
		"no usage":           {reply: reply(valid, ""), requests: 1},
		"reasoning, fence":   {reply: reply("<think>{}</think>\n```json\n"+valid+"\n```", usage), requests: 1, tokens: 120},
		"no JSON mode":       {status: []int{400}, reply: reply(valid, usage), requests: 2, tokens: 120},
		"no temperature":     {status: []int{422, 422}, reply: reply(valid, usage), requests: 3, tokens: 120},
		"busy once":          {status: []int{429}, header: "0", reply: reply(valid, usage), requests: 2, tokens: 120},
		"busy":               {status: []int{503, 503}, header: "0", requests: 2, problem: "has a problem"},
		"busy for long":      {status: []int{429}, header: "60", requests: 1, problem: "limits the request rate"},
		"wrong key":          {status: []int{401}, requests: 1, problem: "API key"},
		"redirect":           {status: []int{307}, requests: 1, problem: "redirects"},
		"unknown model":      {status: []int{400, 400, 400}, requests: 3, problem: "model name"},
		"error in a 200":     {reply: `{"error":{"message":"` + fixtureKey + `"}}`, requests: 1, problem: "chat completion"},
		"prose":              {reply: reply("Sure! "+valid, usage), requests: 1, problem: "valid vote"},
		"unknown votes":      {reply: reply(`{"votes":{"event_0":"send","event_1":"quiet"}}`, usage), requests: 1, problem: "valid vote"},
		"missing event":      {reply: reply(`{"votes":{"event_0":"ignore"}}`, usage), requests: 1, problem: "valid vote"},
		"event out of range": {reply: reply(`{"votes":{"event_0":"ignore","event_7":"ignore"}}`, usage), requests: 1, problem: "valid vote"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+fixtureKey || json.UnmarshalRead(r.Body, &body) != nil {
					t.Error("wrong path, key or body", r.URL.Path)
				}
				requests = append(requests, body)
				if n := len(requests); n <= len(tc.status) {
					w.Header().Set("Retry-After", tc.header)
					w.Header().Set("Location", "/v1/elsewhere")
					w.WriteHeader(tc.status[n-1])
					_, _ = fmt.Fprint(w, "refused "+fixtureKey)
					return
				}
				_, _ = fmt.Fprint(w, tc.reply)
			}))
			defer srv.Close()
			decide, err := Model(srv.URL+"/v1", "vendor/model:free", fixtureKey, 0)
			if err != nil {
				t.Fatal(err)
			}
			batch := Batch{Items: []Item{{Source: "github", Text: "one"}, {Source: "github", Text: "two"}}}
			out, err := decide(t.Context(), batch)
			if len(requests) != tc.requests {
				t.Fatalf("%d requests, want %d", len(requests), tc.requests)
			}
			// Every event carries the name that the votes refer to.
			if sent := fmt.Sprint(requests[0]["messages"]); !strings.Contains(sent, `"name":"event_1","source":"github","text":"two"`) {
				t.Fatal("unnamed event", sent)
			}
			if tc.problem != "" {
				if _, safe := errors.AsType[Problem](err); !safe || !strings.Contains(err.Error(), tc.problem) || strings.Contains(err.Error(), fixtureKey) || out.Answers != nil {
					t.Fatal(out, err)
				}
				return
			}
			if err != nil || out.Tokens != tc.tokens || out.Answers["event_0"] != (Answer{Choice: "digest"}) || out.Answers["event_1"] != (Answer{Choice: "wake"}) {
				t.Fatal(out, err)
			}
			// The next batch starts with what worked.
			if _, err := decide(t.Context(), batch); err != nil || len(requests) != tc.requests+1 || len(requests[tc.requests]) != len(requests[tc.requests-1]) {
				t.Fatal("forgot what the server supports", err)
			}
		})
	}
}

// An invented choice counts for its own event only and is never passed on.
func TestInventedVote(t *testing.T) {
	out, err := votes([]byte(`{"choices":[{"message":{"content":"{\"votes\":{\"event_0\":\"send\",\"event_1\":\"ignore\"}}"}}]}`), 2)
	if err != nil || out.Answers["event_0"] != (Answer{}) || out.Answers["event_1"] != (Answer{Choice: "ignore"}) {
		t.Fatal(out, err)
	}
}

func TestChatModelAddress(t *testing.T) {
	for _, tc := range []struct {
		endpoint string
		ok       bool
	}{
		{"https://provider.example/api/v1", true},
		{"http://192.168.1.20:8000/v1", true},
		{"http://ollama:11434/v1/chat/completions", true},
		{"http://8.8.8.8/v1", false},
		{"http://169.254.169.254/v1", false},
		{"https://user:pass@provider.example/v1", false},
		{"provider.example/v1", false},
	} {
		if _, err := Model(tc.endpoint, "m", "", 0); (err == nil) != tc.ok {
			t.Error(tc.endpoint, err)
		}
	}
	// A name can resolve to anything, so the dialed address decides.
	if dialPrivate("", "[fd00::1]:80", nil) != nil || dialPrivate("", "100.100.1.1:80", nil) != nil || dialPrivate("", "1.1.1.1:80", nil) != errPlainHTTP {
		t.Error("wrong addresses for plain HTTP")
	}
}

type failingTransport struct{ cause error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("private provider URL: %w", f.cause)
}

func TestDecisionTransportErrors(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	local, err := Model("https://fixture.invalid", "fixture", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		http.DefaultTransport = failingTransport{cause}
		for _, decide := range []Decide{local, OpenAI("fixture", DefaultDecisionModel)} {
			_, err := decide(t.Context(), Batch{Items: []Item{{Source: "test", Text: "fixture"}}})
			if err != cause {
				t.Errorf("want bare %v, got %v", cause, err)
			}
		}
	}
}
