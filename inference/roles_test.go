package inference

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"waddleby.local/waddleby/turn"
)

const sol = `{"model":"gpt-6.2-sol","supportedReasoningEfforts":[{"reasoningEffort":"low"}],"serviceTiers":[{"id":"ultrafast"},{"id":"priority"}]}`
const astra = `{"model":"gpt-6.3-astra","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"medium"},{"reasoningEffort":"low"}],"serviceTiers":[{"id":"priority"}]}`

func TestRoleProfiles(t *testing.T) {
	var models []catalogEntry
	if err := json.Unmarshal([]byte("["+sol+","+astra+"]"), &models); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role              turn.Role
		hard, interactive bool
		effort, tier      string
	}{
		{turn.Pip, false, true, "low", "priority"},
		{turn.Pip, true, true, "high", "default"},
		{turn.Robin, true, true, "high", "default"},
		{turn.Pip, false, false, "low", "default"},
		{turn.Robin, false, true, "medium", "priority"},
		{turn.Robin, false, false, "medium", "default"},
		{turn.Wren, false, false, "low", "default"},
		{turn.Owl, false, false, "low", "default"},
		{turn.Kite, false, false, "medium", "default"},
		{turn.Kite, true, false, "high", "default"},
		{turn.Lark, false, false, "medium", "default"},
	} {
		if got := (Profiles{}).choose(tc.role, "", tc.hard, tc.interactive, models); got != (profile{"gpt-6.3-astra", tc.effort, tc.tier}) {
			t.Errorf("%+v got %+v", tc, got)
		}
	}
	models[0].Default = true
	if p := (Profiles{}).choose(turn.Robin, "", false, true, models[:1]); p != (profile{"gpt-6.2-sol", "low", "priority"}) {
		t.Fatal("account fallback", p)
	}
	if p := (Profiles{}).choose(turn.Kite, "my-model", true, false, models); p.model != "my-model" || p.effort != "" || p.tier != "default" {
		t.Fatal(p)
	}
}

func TestProfileOverrides(t *testing.T) {
	var catalog []catalogEntry
	if err := json.Unmarshal([]byte("["+sol+","+astra+","+`{"model":"private/model:v2","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"medium"},{"reasoningEffort":"high"},{"reasoningEffort":"persistent"}],"serviceTiers":[{"id":"priority"}]}`+"]"), &catalog); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		prefs             Profiles
		role              turn.Role
		hard, interactive bool
		group             string
		want              profile
	}{
		{"overrides group", Profiles{"pip": {Model: "private/model:v2", Effort: "high", Speed: "priority"}}, turn.Pip, false, true, "legacy", profile{"private/model:v2", "high", "priority"}},
		{"account", Profiles{"robin": {Model: "default", Effort: "default", Speed: "standard"}}, turn.Robin, false, true, "", profile{"private/model:v2", "", "default"}},
		{"legacy fast group", nil, turn.Pip, false, true, "gpt-6.2-sol", profile{"gpt-6.2-sol", "low", "priority"}},
		{"legacy", nil, turn.Pip, false, true, "gpt-6.3-astra", profile{"gpt-6.3-astra", "low", "priority"}},
		{"no escalation", Profiles{"kite": {Model: "gpt-6.2-sol", Speed: "priority"}, "kite-complex": {Effort: "off", Model: "ignored"}}, turn.Kite, true, false, "", profile{"gpt-6.2-sol", "low", "priority"}},
		{"custom escalation", Profiles{"kite": {Speed: "priority"}, "kite-complex": {Model: "private/model:v2", Effort: "persistent"}}, turn.Kite, true, false, "", profile{"private/model:v2", "persistent", "priority"}},
		{"capabilities", Profiles{"wren": {Model: "gpt-6.3-astra", Effort: "ultra", Speed: "ultrafast"}}, turn.Wren, false, false, "", profile{"gpt-6.3-astra", "low", "priority"}},
		{"background speed", Profiles{"owl": {Model: "gpt-6.2-sol", Speed: "ultrafast"}}, turn.Owl, false, false, "", profile{"gpt-6.2-sol", "low", "ultrafast"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.prefs.Validate(); err != nil {
				t.Fatal(err)
			}
			if got := tc.prefs.choose(tc.role, tc.group, tc.hard, tc.interactive, catalog); got != tc.want {
				t.Errorf("got %+v want %+v", got, tc.want)
			}
		})
	}
	for _, bad := range []Profiles{{"chat": {}}, {"pip": {Speed: "turbo"}}, {"pip": {Model: "not a model"}}, {"robin": {Effort: "off"}}, {"owl": {Effort: "always"}}} {
		if bad.Validate() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestTraceProjection(t *testing.T) {
	if in := stepInput("search_context", []byte(`{"kind":"people","query":"Pat First"}`)); in["query"] != "" {
		t.Fatal("contact in trace")
	}
	in := stepInput("memory_search", []byte(`{"query":"token=example","scope":"global","body":"private note"}`))
	if in["query"] != "Hidden" || in["body"] != "" || in["scope"] != "global" {
		t.Fatal("unsafe argument projection")
	}
	out := stepResult("search_context", `{"results":[{"excerpt":"private content"}],"next":3}`, false, false)
	if out["results"] != "1" || out["next"] != "3" {
		t.Fatal("missing search counts")
	}
	if (turn.Step{Kind: "tool", Name: "memory_read", Output: map[string]string{"note": "cached"}}).Valid() {
		t.Fatal("allowed injected memory body")
	}
}

func TestScopedRecallProtocol(t *testing.T) {
	const ref = "046467dd-c16a-4c5d-9660-1b8066946222"
	const memory = "synthetic direct train preference"
	// Use a paged model list. Each tool response must be acknowledged
	// before the peer sends its next call.
	frames := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1)
	frames = strings.Replace(frames, `{"id":4`, `{"id":100,"result":{"data":[`+sol+`],"nextCursor":"second"}}
{"id":101,"result":{"data":[`+astra+`],"nextCursor":null}}
{"id":4`, 1)
	const calls = `{"id":"s","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"search","tool":"memory_search","arguments":{"scope":"global","category":"","query":"train","offset":0}}}
{"id":"r","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"read","tool":"memory_read","arguments":{"ref":"` + ref + `"}}}
`
	dir := fakePeer(t, `while IFS= read -r msg; do
  printf '%s\n' "$msg" >> "$HOME/requests"
  case "$msg" in *'"method":"initialized"'*) continue ;; esac
  while IFS= read -r frame <&3; do
    printf '%s\n' "$frame"
    case "$frame" in '{"id":'[1234]*|'{"id":"'*) break ;; esac
  done
done 3<<'DATA'
`+frames+start+calls+answer+end+"DATA\n")
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, History: []turn.Line{{Author: "owner", Body: "What seat?"}},
		Memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"preference"}},
		Recall: func(q turn.MemoryQuery) (turn.MemoryPage, error) {
			item := turn.MemoryItem{Ref: ref, Scope: "global"}
			if q.Ref == ref || q.Query == "train" {
				item.Body = memory
			} else {
				t.Fatal(q)
			}
			return turn.MemoryPage{Status: "ok", Items: []turn.MemoryItem{item}}, nil
		},
	}
	a, err := Run(t.Context(), r, nil, nil, Options{})
	if err != nil || a.Final != "Hello!" || a.Metrics.MemorySearches != 1 || a.Metrics.MemoryReads != 1 || a.Metrics.Tier != "priority" {
		t.Fatalf("%+v %v", a, err)
	}
	var callsSeen []turn.Step
	for _, step := range a.Steps {
		if step.Kind == "tool" {
			callsSeen = append(callsSeen, step)
		}
	}
	if len(callsSeen) != 2 || callsSeen[0].Input["query"] != "train" || callsSeen[0].Output["matches"] != "1" || !strings.HasSuffix(callsSeen[0].Output["match 1"], turn.NoteMark+ref) || callsSeen[1].Input["ref"] != ref {
		t.Fatal("missing trace details")
	}
	saved, err := json.Marshal(callsSeen)
	if err != nil || strings.Contains(string(saved), memory) {
		t.Fatal("trace retained note body")
	}
	data, err := os.ReadFile(filepath.Join(dir, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("WADDLEBY_CONTRACT_OUTPUT"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "recall.jsonl"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 10 || !strings.Contains(lines[5], `"cursor":"second"`) ||
		strings.Contains(strings.Join(lines[:8], ""), memory) || !strings.Contains(lines[8], memory) || !strings.Contains(lines[9], memory) {
		t.Fatal("incorrect lazy read protocol")
	}
}

func TestScopedCapabilities(t *testing.T) {
	for _, tc := range []struct {
		s                session
		expected, absent string
	}{
		{session{role: turn.Wren, memory: &turn.MemoryScope{Books: []string{"global"}}}, "memory_search", "start_worker"},
		{session{role: turn.Kite, private: true, memory: &turn.MemoryScope{Refs: []string{"revision"}}}, "memory_read", "memory_search"},
		{session{role: turn.Kite, stage: turn.Investigate, memory: &turn.MemoryScope{Books: []string{"global"}}}, "search_evidence", "create_task"},
		{session{role: turn.Owl, private: true}, "", "dynamicTools"},
		{session{role: turn.Lark, private: true}, "", "dynamicTools"},
	} {
		tc.s.trace = &Trace{}
		if tc.s.memory != nil {
			tc.s.recall = func(turn.MemoryQuery) (turn.MemoryPage, error) { panic("unexpected prefetch") }
		}
		if _, err := tc.s.threadParams("synthetic"); err != nil {
			t.Fatal(err)
		}
		offered := tc.s.trace.Offered
		if tc.expected == "" && len(offered) > 0 || tc.expected != "" && !slices.Contains(offered, tc.expected) || slices.Contains(offered, tc.absent) {
			t.Errorf("unexpected capabilities for %s: check %q or %q", tc.s.role, tc.expected, tc.absent)
		}
	}
}

func TestTraceMCPDetails(t *testing.T) {
	input := stepInput("call_mcp_tool", []byte(`{"account":"work","tool":"list_events","arguments":"{\"pageSize\":15,\"token\":\"hidden-value\",\"query\":\"person@example.org\"}"}`))
	if input["tool"] != "list_events" || input["account"] != "work" || input["hidden fields"] != "1" || input["arguments"] != `{"pageSize":15,"query":"Hidden"}` {
		t.Fatal(input)
	}
	out := stepResult("inspect_mcp_tool", `{"name":"list_events","mode":"allow","read":true,"schema":{"type":"object","properties":{"pageSize":{"type":"integer"}},"required":["pageSize"]}}`, false, false)
	if out["parameters"] != "pageSize (integer)" || out["required"] != "pageSize" || out["name"] != "list_events" {
		t.Fatal(out)
	}
	out = stepResult("call_mcp_tool", `{"events":[{"summary":"Planning","description":"confidential","url":"https://hidden.invalid","body":"hidden","attendees":["person@example.org"]}]}`, false, false)
	if out["match 1"] != `{"summary":"Planning"}` || !(turn.Step{Kind: "tool", Name: "call_mcp_tool", Input: input, Output: out}).Valid() {
		t.Fatal(out)
	}
}

func TestOpenedPictureReachesModel(t *testing.T) {
	const ref = "046467dd-c16a-4c5d-9660-1b8066946222"
	frames := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1)
	frames = strings.Replace(frames, `{"id":4`, `{"id":100,"result":{"data":[`+sol+`],"nextCursor":null}}
{"id":4`, 1)
	const call = `{"id":"r","method":"item/tool/call","params":{"threadId":"t","turnId":"v","namespace":"waddleby","callId":"read","tool":"read_context","arguments":{"ref":"` + ref + `"}}}
`
	dir := fakePeer(t, `while IFS= read -r msg; do
  printf '%s\n' "$msg" >> "$HOME/requests"
  case "$msg" in *'"method":"initialized"'*) continue ;; esac
  while IFS= read -r frame <&3; do
    printf '%s\n' "$frame"
    case "$frame" in '{"id":'[1234]*|'{"id":"'*) break ;; esac
  done
done 3<<'DATA'
`+frames+start+call+answer+end+"DATA\n")
	r := turn.Request{Role: turn.Pip, Interactive: true, Tools: true, Context: true, History: []turn.Line{{Author: "owner", Body: "What did the label say?"}},
		Lookup: func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			if q.Source != "context/open" || q.Query != ref {
				t.Error("wrong lookup", q)
			}
			return turn.SnapshotPage{Hits: []turn.ContextHit{{Ref: ref, Kind: "pictures", Excerpt: "A router.", JPEG: []byte("jpeg bytes")}}}, nil
		}}
	if _, err := Run(t.Context(), r, nil, nil, Options{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var reply struct {
		Result struct {
			Items []map[string]string `json:"contentItems"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &reply); err != nil {
		t.Fatal(err)
	}
	items := reply.Result.Items
	if len(items) != 2 || !strings.Contains(items[0]["text"], "A router.") || strings.Contains(items[0]["text"], "jpeg") ||
		items[1]["type"] != "inputImage" || items[1]["imageUrl"] != jpegURL([]byte("jpeg bytes")) {
		t.Fatal("wrong picture result", items)
	}
}

// Private work sees no owner files, apart from the one picture it describes.
func TestPrivatePictureScope(t *testing.T) {
	image := &turn.Attachment{Name: "Call picture", JPEG: []byte("jpeg")}
	for name, tc := range map[string]struct {
		request turn.Request
		ok      bool
	}{
		"describe":     {turn.Request{Role: turn.Owl, File: image}, true},
		"investigator": {turn.Request{Role: turn.Kite, File: image}, false},
		"with memory":  {turn.Request{Role: turn.Owl, File: image, Memory: &turn.MemoryScope{}}, false},
		"document":     {turn.Request{Role: turn.Owl, File: &turn.Attachment{Name: "Notes", Text: "text"}}, false},
	} {
		tc.request.Private = true
		tc.request.History = []turn.Line{{Author: "owner", Body: "{}"}}
		if _, err := validatedTranscript(tc.request, nil); (err == nil) != tc.ok {
			t.Error(name, err)
		}
	}
}
