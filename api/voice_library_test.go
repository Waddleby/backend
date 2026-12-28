package api

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings/records"
)

func TestVoiceLibrary(t *testing.T) {
	vault := t.TempDir()
	s := New(nil)
	s.EnableVoice(func() string { return "fake" })
	s.voices.dir = vault
	const token = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	call := func(path, body string, status int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, "/v1/chat/voice"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Waddleby-Contract", "v1")
		w := httptest.NewRecorder()
		s.Handler(token).ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("voice %s got %d expected %d", path, w.Code, status)
		}
		return w.Body.String()
	}
	if len(builtInVoices) != 48 {
		t.Fatal("catalog incomplete")
	}
	for _, id := range []string{"marin", "cedar", "coral"} {
		var clip struct {
			Audio []byte `json:"audio"`
		}
		raw := call("/preview", `{"options":{"voice":"`+id+`"},"live":false}`, 200)
		if json.Unmarshal([]byte(raw), &clip) != nil || len(clip.Audio) < 48000 || string(clip.Audio[:4]) != "RIFF" {
			t.Fatal("missing sample", id)
		}
	}
	call("/preview", `{"options":{"voice":"flitz"},"live":false}`, 422)
	call("/preview", `{"options":{"voice":"../private"}}`, 422)
	calls := 0
	s.voices.transport = fakeLive(func(r *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/audio/voices" || strings.Contains(string(body), "private") || !strings.Contains(string(body), "adult female") || !strings.Contains(string(body), "energetic") {
			t.Fatal("unsafe synthesis payload")
		}
		code := 201
		if calls > 1 {
			code = 429
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`{"id":"voice_secret"}`))}, nil
	})
	const create = `{"action":"create","revision":0,"gender":"Female","options":{"voice":"marin","instructions":"private"},"traits":{"enthusiasm":"More","tone":"private"}}`
	result := call("/settings", create, 200)
	if strings.Contains(result, "voice_secret") {
		t.Fatal("leaked provider ID")
	}
	var reply struct {
		Created  string `json:"created"`
		Revision int    `json:"revision"`
	}
	if json.Unmarshal([]byte(result), &reply) != nil || reply.Created == "" || reply.Revision != 2 {
		t.Fatal("missing generated voice")
	}
	call("/settings", create, 409)
	call("/settings", `{"action":"save","revision":2,"options":{"voice":"voice_secret"}}`, 422)
	call("/settings", `{"action":"save","revision":2,"options":{"voice":"`+reply.Created+`","timing":"Give me time","greeting":"Greet me","language":"German","instructions":"Voice only"}}`, 200)
	call("/settings", strings.Replace(create, "revision\":0", "revision\":3", 1), 502)
	if calls != 2 {
		t.Fatal("unexpected retry")
	}
	saved, err := records.Read[voiceLibrary](vault, "voices")
	if err != nil || saved.Options["voice"] != reply.Created {
		t.Fatal("lost previous selection")
	}
	session, ok := saved.session(reply.Created, "normal", false, chat.CallProfile{Name: "Pip"})
	b, _ := json.Marshal(session)
	if !ok || session["speech_eagerness"] != "low" || session["model"] != "gpt-live-1.2" || !strings.Contains(string(b), "voice_secret") || !strings.Contains(string(b), "Voice only") || session["input"] != nil || !strings.Contains(saved.greeting(chat.CallProfile{}), "Greet the caller now in German") {
		t.Fatal("wrong live configuration")
	}
}

func TestRecoverVoiceAfterTimeout(t *testing.T) {
	posts := 0
	v := liveVoice{transport: fakeLive(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			posts++
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"other","prompt":"calm","name":"unrelated"},{"name":"Waddleby custom-ours","prompt":"calm","id":"found"}]}`))}, nil
	})}
	target := generatedVoice{Choice: voiceChoice{ID: "custom-ours"}, Prompt: "calm"}
	for _, first := range []bool{true, false} {
		id, err := v.obtain(t.Context(), target, first)
		if err != nil || id != "found" || posts != 1 {
			t.Fatal("failed to reconcile", err)
		}
	}
}
