package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/chat"
	"waddleby.local/waddleby/settings/records"
)

const liveModel = "gpt-live-1.2"

// Published prices of liveModel per minute of call. Update them together.
// Video is added to voice while the caller shares it.
type voiceRates struct {
	Currency string  `json:"currency"`
	Voice    float64 `json:"voice"`
	Video    float64 `json:"video"`
}

var liveRates = voiceRates{Currency: "USD", Voice: 0.05, Video: 0.02}

type voiceChoice struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Group string `json:"group"`
}
type voiceField struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Choices []string `json:"choices"`
}

var voiceFields = []voiceField{
	{"language", "Language", []string{"English", "German", "French", "Italian", "Spanish", "Portuguese", "Japanese", "Korean", "Mandarin", "Arabic", "Turkish", "Hindi"}},
	{"accent", "Accent", []string{"Swiss", "German", "Austrian", "American", "British", "Irish", "Australian", "French", "Italian", "Spanish", "Indian"}},
	{"pace", "Speaking pace", []string{"Relaxed", "Quick"}},
	{"timing", "Reply timing", []string{"Give me time", "Respond sooner"}},
	{"delivery", "Speaking style", []string{"Calm", "Lively", "Direct"}},
	{"expression", "Expressiveness", []string{"Subtle", "Expressive"}},
	{"interruptions", "Interruptions", []string{"Yield quickly", "Ignore brief acknowledgements"}},
	{"length", "Spoken answers", []string{"Brief", "Step by step"}},
	{"questions", "Follow-up questions", []string{"Fewer", "More"}},
	{"greeting", "Start the call", []string{"Greet me", "Wait for me"}},
}
var builtInVoices = func() []voiceChoice {
	var out []voiceChoice
	for _, g := range [][2]string{
		{"Original", "marin cedar alloy ash ballad coral echo sage shimmer verse"},
		{"German", "nuri juni flitz"}, {"English · North America", "gleam meridian"}, {"English · UK", "halo vesper"}, {"English · Ireland", "willow stone"}, {"English · Australia", "pearl quartz ripple"}, {"English · India", "aabha"}, {"English · Philippines", "beacon"}, {"English · Southern US", "delta cinder"},
		{"French", "brise sillage"}, {"Spanish · Spain", "senda lino"}, {"Spanish · Mexico", "luciernaga destello"}, {"Spanish · Argentina", "calandria compas hornero"}, {"Portuguese · Brazil", "bossa tempo"}, {"Mandarin", "bailin tanyang"}, {"Japanese", "harema shida"}, {"Korean", "noeul sandeul"}, {"Hindi", "nira"}, {"Arabic · Egypt", "yomna nader"}, {"Turkish", "yaz orkun"},
	} {
		for id := range strings.FieldsSeq(g[1]) {
			out = append(out, voiceChoice{id, strings.ToUpper(id[:1]) + id[1:], g[0]})
		}
	}
	return out
}()

// The public ID identifies an installation-local choice. Only the server
// resolves a generated voice into its provider ID and synthesis prompt.
type generatedVoice struct {
	Choice             voiceChoice
	ProviderID, Prompt string
}
type voiceLibrary struct {
	Revision int
	Options  map[string]string
	Saved    []generatedVoice
	Pending  *generatedVoice `json:"pending,omitempty"`
}
type voiceVault struct {
	transport http.RoundTripper
	mu        sync.Mutex
	dir       string
	creating  bool
	playing   bool
}
type voiceEdit struct {
	Action   string            `json:"action"`
	Revision int               `json:"revision"`
	Options  map[string]string `json:"options"`
	Gender   string            `json:"gender,omitempty"`
	Traits   map[string]string `json:"traits,omitempty"`
}

func (v *voiceVault) read() (voiceLibrary, error) {
	data, err := records.Read[voiceLibrary](v.dir, "voices")
	if data.Options == nil {
		data.Options = map[string]string{"voice": "marin"}
	}
	return data, err
}
func (data voiceLibrary) resolve(id string) (any, string, bool) {
	for _, v := range data.Saved {
		if v.Choice.ID == id {
			return map[string]string{"id": v.ProviderID}, v.Prompt, true
		}
	}
	if slices.ContainsFunc(builtInVoices, func(v voiceChoice) bool { return id == v.ID }) {
		return id, "", true
	}
	return nil, "", false
}
func (data voiceLibrary) valid(options map[string]string) bool {
	if _, _, ok := data.resolve(options["voice"]); !ok {
		return false
	}
	for k, v := range options {
		if k == "voice" {
			continue
		}
		if k == "instructions" {
			if utf8.RuneCountInString(v) > 500 || strings.ContainsRune(v, 0) {
				return false
			}
			continue
		}
		if !slices.ContainsFunc(voiceFields, func(f voiceField) bool { return f.Key == k && (v == "" || slices.Contains(f.Choices, v)) }) {
			return false
		}
	}
	return true
}
func voiceResponse(w http.ResponseWriter, data voiceLibrary, created string) {
	choices := make([]voiceChoice, 0, len(data.Saved)+len(builtInVoices))
	for _, v := range data.Saved {
		choices = append(choices, v.Choice)
	}
	_ = json.MarshalWrite(w, map[string]any{"enabled": true, "rates": liveRates, "samples": sampledVoices, "revision": data.Revision, "options": data.Options, "voices": append(choices, builtInVoices...), "fields": voiceFields, "created": created, "pending": data.Pending != nil})
}
func (s *Server) voiceStatus(w http.ResponseWriter, r *http.Request) {
	if s.currentVoice() == nil {
		_ = json.MarshalWrite(w, map[string]bool{"enabled": false})
		return
	}
	s.voices.mu.Lock()
	defer s.voices.mu.Unlock()
	data, err := s.voices.read()
	if err != nil {
		problem(w, 503, "voice_settings_unavailable")
		return
	}
	voiceResponse(w, data, "")
}
func (s *Server) editVoice(w http.ResponseWriter, r *http.Request) {
	provider := s.currentVoice()
	if provider == nil {
		problem(w, 404, "voice_disabled")
		return
	}
	raw, ok := readBody(w, r, "invalid_voice_settings")
	if !ok {
		return
	}
	var edit voiceEdit
	if json.Unmarshal(raw, &edit, json.RejectUnknownMembers(true)) != nil {
		problem(w, 422, "invalid_voice_settings")
		return
	}
	v := &s.voices
	v.mu.Lock()
	defer v.mu.Unlock()
	data, err := v.read()
	if err != nil {
		problem(w, 503, "voice_settings_unavailable")
		return
	}
	if v.creating || data.Revision != edit.Revision {
		problem(w, 409, "voice_changed")
		return
	}
	if !data.valid(edit.Options) {
		problem(w, 422, "invalid_voice_settings")
		return
	}
	created := ""
	switch edit.Action {
	case "save":
		data.Options = edit.Options
		data.Revision++
	case "create", "recover":
		if edit.Action == "create" {
			if data.Pending != nil {
				problem(w, 409, "voice_changed")
				return
			}
			if (edit.Gender != "Male" && edit.Gender != "Female") || len(data.Saved) >= 100 {
				problem(w, 422, "invalid_voice_settings")
				return
			}
			// Persist the request identity before the non-idempotent provider call.
			// A replay or restart can only look up this exact voice.
			name := "Custom " + edit.Gender + " · " + time.Now().UTC().Format("02 Jan 15:04 UTC")
			data.Pending = &generatedVoice{Choice: voiceChoice{"custom-" + rand.Text(), name, "My voices"}, Prompt: voiceDescription(edit)}
			data.Revision++
			if records.Save(v.dir, "voices", data) != nil {
				problem(w, 503, "voice_settings_unavailable")
				return
			}
		} else if data.Pending == nil {
			problem(w, 409, "voice_changed")
			return
		}
		v.creating = true
		v.mu.Unlock()
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(100 * time.Second))
		id, err := provider.obtain(context.WithoutCancel(r.Context()), *data.Pending, edit.Action == "create")
		v.mu.Lock()
		v.creating = false
		if err != nil {
			if errors.Is(err, errRejected) {
				data.Pending = nil
				if records.Save(v.dir, "voices", data) != nil {
					problem(w, 503, "voice_settings_unavailable")
					return
				}
			}
			problem(w, 502, "voice_creation_failed")
			return
		}
		created = data.Pending.Choice.ID
		data.Pending.ProviderID = id
		data.Saved = append(data.Saved, *data.Pending)
		data.Pending = nil
		data.Revision++
	case "dismiss":
		if data.Pending == nil {
			problem(w, 409, "voice_changed")
			return
		}
		data.Pending = nil
		data.Revision++
	default:
		problem(w, 422, "invalid_voice_settings")
		return
	}
	if records.Save(v.dir, "voices", data) != nil {
		problem(w, 503, "voice_settings_unavailable")
		return
	}
	voiceResponse(w, data, created)
}

func voiceDescription(e voiceEdit) string {
	// Never interpolate a chat message, biography, sample reply or free-form
	// call instruction into a provider-stored description.
	parts := []string{"An original adult " + strings.ToLower(e.Gender) + " voice for a personal assistant. Natural, clear articulation and a smooth conversational rhythm."}
	if tone := chat.VocalTraits(e.Traits); tone != "" {
		parts = append(parts, tone)
	}
	if e.Options["language"] != "" {
		parts = append(parts, "Speak "+e.Options["language"]+".")
	}
	if e.Options["accent"] != "" {
		parts = append(parts, "Use a "+e.Options["accent"]+" accent.")
	}
	for _, k := range []string{"delivery", "expression", "pace"} {
		if v := e.Options[k]; v != "" {
			parts = append(parts, k+": "+v+".")
		}
	}
	return strings.Join(parts, " ")
}

var errVoice = errors.New("voice provider unavailable")

var errRejected = errors.New("voice request rejected")

func (v *liveVoice) obtain(ctx context.Context, pending generatedVoice, create bool) (string, error) {
	name := "Waddleby " + pending.Choice.ID
	if create {
		start, cancel := context.WithTimeout(ctx, 75*time.Second)
		id, err := v.create(start, name, pending.Prompt)
		cancel()
		if err == nil || errors.Is(err, errRejected) {
			return id, err
		}
	}
	// Reconcile a lost response by exact request name and prompt, without
	// importing unrelated voices or issuing another creation request.
	lookup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(lookup, http.MethodGet, "https://api.openai.com/v1/audio/voices", nil)
	req.Header.Set("Authorization", "Bearer "+v.key)
	res, err := v.transport.RoundTrip(req)
	if err != nil {
		return "", errVoice
	}
	defer func() { _ = res.Body.Close() }()
	var list struct {
		Data []struct {
			Name   string `json:"name"`
			ID     string `json:"id"`
			Prompt string `json:"prompt"`
		} `json:"data"`
	}
	if res.StatusCode != 200 || json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &list) != nil {
		return "", errVoice
	}
	for _, voice := range list.Data {
		if voice.Name == name && voice.Prompt == pending.Prompt && voice.ID != "" && len(voice.ID) <= 128 {
			return voice.ID, nil
		}
	}
	return "", errVoice
}

func (v *liveVoice) create(ctx context.Context, name, prompt string) (string, error) {
	b, err := json.Marshal(map[string]string{"model": "auto", "type": "prompt", "name": name, "prompt": prompt})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.openai.com/v1/audio/voices", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+v.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := v.transport.RoundTrip(req)
	if err != nil {
		return "", errVoice
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != 408 {
		return "", errRejected
	}
	if res.StatusCode != 200 && res.StatusCode != 201 {
		return "", errVoice
	}
	var result struct {
		ID string `json:"id"`
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 32769))
	if err != nil || len(body) > 32768 || json.Unmarshal(body, &result) != nil || len(result.ID) > 128 || strings.TrimSpace(result.ID) == "" {
		return "", errVoice
	}
	return result.ID, nil
}
