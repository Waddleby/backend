package api

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
			s.EnableVoice(func() string { return "fixture" })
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
		v := liveVoice{key: "test", transport: fakeLive(func(r *http.Request) (*http.Response, error) {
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
		session, _ := data.session("marin", "normal", false, chat.CallProfile{Name: "River"})
		answer, id, ok := v.answer(t.Context(), "offer", session)
		if ok != (status == 201) || ok && (answer != "v=0 answer" || id != "private") || !ok && answer != "" {
			t.Fatal(status, ok)
		}
	}
}

func TestLiveCallOpensOnceUnlessWaiting(t *testing.T) {
	known := chat.CallProfile{Name: "Pip", Caller: "Sam", Now: time.Date(2031, 5, 4, 18, 30, 0, 0, time.UTC), Recent: `{"from":"caller","minutesAgo":3,"text":"Which train?"}` + "\n"}
	for _, choice := range []string{"", "Greet me", "Wait for me"} {
		for _, profile := range []chat.CallProfile{{Name: "Pip"}, known} {
			data := voiceLibrary{Options: map[string]string{"greeting": choice}}
			session, ok := data.session("marin", "normal", false, profile)
			cue := data.greeting(profile)
			// The contract limits the cue. Clients repeat it to the provider unchanged.
			if !ok || session["input"] != nil || (cue != "") != (choice != "Wait for me") || len(cue) > 512 || strings.Contains(cue, "Sam") {
				t.Fatalf("wrong opening for %q: %q", choice, cue)
			}
			instructions := session["instructions"].(string)
			for _, part := range []string{`"Sam"`, "Sunday at 18:30", "Which train?"} {
				if strings.Contains(instructions, part) != (profile.Caller != "") {
					t.Errorf("context of the call: %q", part)
				}
			}
		}
	}
}

func TestVideoOffer(t *testing.T) {
	const audio = "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=sendrecv\r\n"
	const events = "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n"
	const camera = "m=video 9 UDP/TLS/RTP/SAVPF 96\r\na=sendonly\r\na=rtpmap:96 H264/90000\r\n"
	for name, tc := range map[string]struct {
		sdp       string
		video, ok bool
	}{
		"older app":        {audio + events, false, true},
		"camera offered":   {audio + camera + events, true, true},
		"no microphone":    {"v=0\r\n" + camera + events, true, false},
		"no events":        {audio + camera, true, false},
		"asks for video":   {audio + strings.Replace(camera, "sendonly", "sendrecv", 1) + events, false, false},
		"another codec":    {audio + strings.Replace(camera, "H264", "VP8", 1) + events, false, false},
		"two cameras":      {audio + camera + camera + events, false, false},
		"direction missed": {audio + strings.Replace(camera, "a=sendonly\r\n", "", 1) + events + "a=sendonly\r\n", false, false},
	} {
		if video, ok := checkOffer(tc.sdp); ok != tc.ok || ok && video != tc.video {
			t.Errorf("%s: video %t, accepted %t", name, video, ok)
		}
	}
	for _, video := range []bool{false, true} {
		session, _ := voiceLibrary{}.session("marin", "normal", video, chat.CallProfile{Name: "Pip"})
		if strings.Contains(session["instructions"].(string), "camera") != video {
			t.Error("camera guidance does not match the offer", video)
		}
	}
}
