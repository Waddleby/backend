package api

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waddleby.local/waddleby/chat"
)

type fakeLive func(*http.Request) (*http.Response, error)

func (f fakeLive) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestLiveSignaling(t *testing.T) {
	const owner = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	s := New(nil)
	for _, tc := range []struct {
		token   string
		enabled bool
		want    int
	}{{"", false, 401}, {owner, false, 404}, {owner, true, 422}} {
		if tc.enabled {
			s.EnableVoice(func() VoiceProvider { return VoiceProvider{URL: OpenAIVoice, Key: "fixture", Model: LiveModel} })
		}
		r := httptest.NewRequest("POST", "/v1/chat/voice", strings.NewReader(`{"transport":{"type":"sip"}}`))
		r.Header.Set("X-Waddleby-Contract", "v1")
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		s.Handler(owner).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(w.Code)
		}
	}
	for _, status := range []int{201, 307, 429} {
		v := liveVoice{URL: OpenAIVoice, Key: "test", Model: LiveModel, transport: fakeLive(func(r *http.Request) (*http.Response, error) {
			var body struct {
				Session struct {
					Instructions string `json:"instructions"`
					Delegation   struct {
						Type string `json:"type"`
					} `json:"delegation"`
				} `json:"session"`
				Transport map[string]string `json:"transport"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || !strings.Contains(body.Session.Instructions, "slow speaking pace") || !strings.Contains(body.Session.Instructions, "one step per turn") || !strings.Contains(body.Session.Instructions, "River") || body.Session.Delegation.Type != "client" || body.Transport["type"] != "webrtc" || body.Transport["sdp"] != "offer" || r.Header.Get("Authorization") != "Bearer test" {
				t.Fatal("invalid signaling request", err)
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"session":{"id":"private"},"transport":{"type":"webrtc","sdp":"v=0 answer"}}`))}, nil
		})}
		data := voiceLibrary{Options: map[string]string{"length": "Step by step", "pace": "Relaxed"}}
		session, _ := data.session(LiveModel, "marin", "normal", false, chat.CallProfile{Name: "River"})
		answer, id, ok := v.answer(t.Context(), "offer", session)
		if ok != (status == 201) || ok && (answer != "v=0 answer" || id != "private") || !ok && answer != "" {
			t.Fatal(status, ok)
		}
	}
}
