package api

import (
	"bytes"
	"context"
	"embed"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"waddleby.local/waddleby/chat"
)

// Generated once via GPT-Live 1.2 with stock settings and a fixed greeting.
// No owner choices, microphone audio or credentials are embedded.
//
//go:embed samples/*.wav
var samples embed.FS
var sampledVoices = []string{"marin", "cedar", "coral"}

func (s *Server) previewVoice(w http.ResponseWriter, r *http.Request) {
	v := s.currentVoice()
	if v == nil {
		problem(w, 404, "voice_disabled")
		return
	}
	raw, ok := readBody(w, r, "invalid_voice_settings")
	if !ok {
		return
	}
	var request struct {
		Live    bool              `json:"live"`
		Options map[string]string `json:"options"`
		Traits  map[string]string `json:"traits,omitempty"`
	}
	if json.Unmarshal(raw, &request, json.RejectUnknownMembers(true)) != nil {
		problem(w, 422, "invalid_voice_settings")
		return
	}
	// Fail closed if a stock sample is missing. A preview may only spend
	// credits when the client explicitly requested synthesis.
	if !request.Live {
		id := request.Options["voice"]
		if !slices.Contains(sampledVoices, id) {
			problem(w, 422, "invalid_voice_settings")
			return
		}
		wav, err := samples.ReadFile("samples/" + id + ".wav")
		if err != nil {
			problem(w, 503, "voice_preview_failed")
			return
		}
		_ = json.MarshalWrite(w, map[string][]byte{"audio": wav})
		return
	}
	s.voices.mu.Lock()
	if s.voices.playing {
		s.voices.mu.Unlock()
		problem(w, 429, "preview_busy")
		return
	}
	data, err := s.voices.read()
	s.voices.playing = true
	s.voices.mu.Unlock()
	defer func() { s.voices.mu.Lock(); s.voices.playing = false; s.voices.mu.Unlock() }()
	if err != nil {
		problem(w, 503, "voice_settings_unavailable")
		return
	}
	if !data.valid(request.Options) {
		problem(w, 422, "invalid_voice_settings")
		return
	}
	data.Options = request.Options
	ctx, cancel := context.WithTimeout(r.Context(), 14*time.Second)
	defer cancel()
	clip, err := v.sample(ctx, "wss://api.openai.com/v1/live/sessions", data, request.Traits)
	if err != nil {
		problem(w, 502, "voice_preview_failed")
		return
	}
	_ = json.MarshalWrite(w, map[string][]byte{"audio": clip})
}

// A preview never opens the owner's microphone or exposes a delegation
// channel. Send silence in real time and close after a single short phrase.
func (v *liveVoice) sample(ctx context.Context, url string, data voiceLibrary, traits map[string]string) ([]byte, error) {
	o := data.Options
	voice, prompt, ok := data.resolve(o["voice"])
	if !ok {
		return nil, errVoice
	}
	lang := o["language"]
	if lang == "" {
		lang = "English"
	}
	var style strings.Builder
	style.WriteString(strings.TrimSpace(prompt + " " + chat.VocalTraits(traits)))
	for _, key := range []string{"delivery", "accent", "expression", "pace"} {
		if o[key] != "" {
			style.WriteString(" " + key + ": " + o[key] + ".")
		}
	}
	session := map[string]any{"model": liveModel, "instructions": "You are demonstrating a synthetic voice. " + style.String() + " Speak only once. Use " + lang + ".",
		"input":      opening("Immediately say the equivalent of 'Hi, I’m here to help you plan your day.' in " + lang + ". Then remain silent."),
		"audio":      map[string]any{"format": map[string]any{"type": "audio/pcm", "rate": 24000}, "output": map[string]any{"voice": voice}},
		"delegation": map[string]string{"type": "client"}}
	client := &http.Client{Transport: v.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + v.key}}})
	if err != nil {
		return nil, errVoice
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(1 << 20)
	if wsjson.Write(ctx, conn, map[string]any{"type": "session.start", "session": session}) != nil {
		return nil, errVoice
	}
	var start struct {
		Type string `json:"type"`
	}
	if wsjson.Read(ctx, conn, &start) != nil || start.Type != "session.started" {
		return nil, errVoice
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		silence := map[string]any{"type": "session.input_audio.append", "audio": make([]byte, 4800)}
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if wsjson.Write(ctx, conn, silence) != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	var pcm []byte
	const maxBytes = 48000 * 7
	lastVoice := 0
	for len(pcm) < maxBytes {
		var ev struct {
			Type  string         `json:"type"`
			Delta jsontext.Value `json:"delta"`
		}
		if wsjson.Read(ctx, conn, &ev) != nil {
			break
		}
		if ev.Type == "error" {
			return nil, errVoice
		}
		if ev.Type != "session.output_audio.delta" {
			continue
		}
		var chunk []byte
		if json.Unmarshal(ev.Delta, &chunk) != nil || len(chunk)%2 != 0 {
			return nil, errVoice
		}
		for i := 0; i < len(chunk); i += 2 {
			value := int16(binary.LittleEndian.Uint16(chunk[i:]))
			if value > 200 || value < -200 {
				lastVoice = len(pcm) + i + 2
			}
		}
		pcm = append(pcm, chunk...)
		if lastVoice > 0 && len(pcm)-lastVoice >= 33600 {
			break
		}
	}
	if lastVoice == 0 || ctx.Err() != nil {
		return nil, errVoice
	}
	return wave(pcm[:min(len(pcm), maxBytes)]), nil
}
func wave(pcm []byte) []byte {
	var out bytes.Buffer
	write := func(v any) { _ = binary.Write(&out, binary.LittleEndian, v) }
	out.WriteString("RIFF")
	write(uint32(36 + len(pcm)))
	out.WriteString("WAVEfmt ")
	write(uint32(16))
	write(uint16(1))
	write(uint16(1))
	write(uint32(24000))
	write(uint32(48000))
	write(uint16(2))
	write(uint16(16))
	out.WriteString("data")
	write(uint32(len(pcm)))
	out.Write(pcm)
	return out.Bytes()
}
