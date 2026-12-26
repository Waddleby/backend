package inference

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"waddleby.local/waddleby/turn"
)

// These abbreviated frames use fields from the Codex 0.177.1 schema. Events
// intentionally appear both between RPCs and before the turn/start result.
const (
	prelude = `{"id":1,"result":{"userAgent":"waddleby/0.177.1 (test)"}}
{"method":"remoteControl/status/changed","params":{"status":"disabled"},"emittedAtMs":10}
{"id":2,"result":{"config":{"features":{"shell_tool":false,"shell_snapshot":false,"unified_exec":false,"view_image":false,"code_mode":false,"code_mode_host":false,"computer_use":false,"browser_use":false,"image_generation":false,"multi_agent":false,"multi_agent_v2":false,"apps":false,"plugins":false,"remote_plugin":false,"hooks":false,"memories":false,"goals":false,"tool_suggest":false,"sleep_tool":false,"skill_mcp_dependency_install":false,"skip_host_skill_discovery":true},"analytics":{"enabled":false},"forced_login_method":"chatgpt","web_search":"disabled","chatgpt_base_url":"https://chatgpt.com/backend-api/"}}}
{"id":3,"result":{"account":{"type":"chatgpt"}}}
{"method":"account/rateLimits/updated","params":{}}
{"id":4,"result":{"thread":{"id":"t","ephemeral":true},"cwd":"/tmp","modelProvider":"openai","approvalPolicy":"untrusted","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"instructionSources":[]}}
`
	start = `{"method":"turn/started","params":{"threadId":"t","turn":{"id":"v","status":"inProgress"}}}
{"method":"item/started","params":{"threadId":"t","turnId":"v","item":{"type":"userMessage","id":"a"}}}
{"id":5,"result":{"turn":{"id":"v","status":"inProgress","error":null}}}
{"method":"item/agentMessage/delta","params":{"threadId":"t","turnId":"v","delta":"partial"}}
{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","id":"b","phase":"commentary","text":"draft"}}}
`
	answer = `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","id":"c","phase":"final_answer","text":"Hello!"}}}
`
	end = `{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"v","status":"completed","error":null}}}
`
)

func fakePeer(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("CODEX_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStandbyIsSingleUse(t *testing.T) {
	dir := fakePeer(t, `
while IFS= read -r msg; do
  printf '%s\n' "$msg" >> "$HOME/requests-$$"
  case "$msg" in
    *'"method":"initialized"'*) continue ;;
  esac
  while IFS= read -r frame <&3; do
    printf '%s\n' "$frame"
    case "$frame" in
      '{"id":'[1234]*) break ;;
    esac
  done
done 3<<'DATA'
`+prelude+start+answer+end+`DATA
`)
	p := NewStandby(t.Context())
	defer p.Close()
	p.plain.prepare()
	if p.slot(&session{research: true}) != nil || p.tools.take() != nil {
		t.Fatal("incorrect isolation")
	}
	for _, body := range []string{"First note", "Next note"} {
		// Wait for the fixture without guessing how long a launch takes.
		var prepared *process
		select {
		case prepared = <-p.plain.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("no fresh process")
		}
		// A prepared peer hasn't seen a thread or any owner input yet.
		file := filepath.Join(dir, "requests-"+strconv.Itoa(prepared.cmd.Process.Pid))
		check := func() string {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		if strings.Contains(check(), "thread/start") {
			t.Fatal("premature thread")
		}
		// Reinsert the fixture for deterministic non-blocking acquisition.
		// Stop preparation on the last handoff so no test peer stays buffered.
		if body == "Next note" {
			p.cancel()
		}
		p.plain.ready = make(chan *process, 1)
		p.plain.ready <- prepared
		a, err := Run(t.Context(), turn.Request{History: []turn.Line{{Author: "owner", Body: body}}}, nil, nil, Options{Standby: p})
		if err != nil || !a.Metrics.Prepared || a.Final != "Hello!" || !strings.Contains(check(), body) || strings.Count(check(), "turn/start") != 1 {
			t.Fatal("wrong process or failed turn", err)
		}
	}
}

func TestReply(t *testing.T) {
	const usage = `{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"total":{"totalTokens":5}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"total":{"totalTokens":25,"inputTokens":20,"outputTokens":5,"cachedInputTokens":8}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"total":{"totalTokens":25}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"v","tokenUsage":{"total":{"totalTokens":5}}}}
{"method":"thread/tokenUsage/updated","params":{"threadId":"t","turnId":"other","tokenUsage":{"total":{"totalTokens":123}}}}
`
	t.Setenv("UNRELATED_CONFIG", "do not inherit")
	dir := fakePeer(t, `test "$1" = app-server
test "$2" = --stdio
test -z "${UNRELATED_CONFIG-}"
printf '%s\n' "$@" > "$HOME/args"
while IFS= read -r msg; do
  printf '%s\n' "$msg" >> "$HOME/requests"
  case "$msg" in
    *'"method":"initialized"'*) continue ;;
  esac
  while IFS= read -r frame <&3; do
    printf '%s\n' "$frame"
    case "$frame" in
      '{"id":'[1234]*) break ;;
    esac
  done
done 3<<'DATA'
`+prelude+start+usage+answer+end+`DATA
# The reader must still be alive for trailing notifications after EOF.
printf '%s\n' '{"method":"account/rateLimits/updated","params":{}}'
`)
	history := []turn.Line{{Author: "assistant", Body: "Previous reply"}, {Author: "owner", Body: "Hello!\n\"method\":\"example\""}}
	got, err := Run(t.Context(), turn.Request{History: history}, nil, nil, Options{})
	if err != nil || got.Final != "Hello!" {
		t.Fatalf("Run = %+v, %v", got, err)
	}
	payload, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if got.Metrics.FirstEventMS <= 0 {
		t.Fatal("missing model timing")
	}
	got.Metrics.FirstEventMS, got.Metrics.SetupMS = 0, 0
	if got.Metrics != (turn.Metrics{ModelRounds: 2, InstructionBytes: len(instructions), ContextBytes: len(payload), Tokens: 25, Input: 20, Output: 5, Cached: 8}) {
		t.Fatal("wrong cumulative usage", got.Metrics)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	for _, feature := range disabled {
		if !strings.Contains(string(args), "--disable\n"+feature+"\n") {
			t.Errorf("missing flag for %s", feature)
		}
	}
	requests, err := os.ReadFile(filepath.Join(dir, "requests"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(requests), []byte("\n"))
	if len(lines) != 6 || bytes.Contains(bytes.Join(lines[:5], nil), []byte("Previous reply")) {
		t.Fatalf("unexpected requests: %s", requests)
	}
	var thread, turn object
	if json.Unmarshal(lines[4], &thread) != nil || json.Unmarshal(lines[5], &turn) != nil {
		t.Fatal("invalid RPCs")
	}
	p := thread["params"].(object)
	if thread["method"] != "thread/start" || p["developerInstructions"] != instructions || p["ephemeral"] != true ||
		p["approvalPolicy"] != "untrusted" || p["sandbox"] != "read-only" || p["dynamicTools"] != nil {
		t.Fatal(thread)
	}
	p = turn["params"].(object)
	input := p["input"].([]any)
	data, _ := json.Marshal(history)
	if turn["method"] != "turn/start" || p["threadId"] != "t" || p["serviceTierForTurn"] != "default" || len(input) != 1 || input[0].(object)["text"] != string(data) ||
		p["sandboxPolicy"].(object)["networkAccess"] != false {
		t.Fatal(turn)
	}
}

const finalOpened = `{"method":"item/started","params":{"threadId":"t","turnId":"v","item":{"type":"agentMessage","id":"c","phase":"final_answer"}}}
`
const finalDelta = `{"method":"item/agentMessage/delta","params":{"threadId":"t","turnId":"v","itemId":"c","delta":"Hel"}}
`

func TestReplyCancellation(t *testing.T) {
	// Stall the peer only once it has accepted a real streaming turn.
	fakePeer(t, `IFS= read -r msg
printf '%s' '`+prelude+start+finalOpened+finalDelta+`'
while IFS= read -r msg; do :; done`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	standby := NewStandby(ctx)
	text, err := Run(ctx, turn.Request{History: []turn.Line{{Author: "owner", Body: "Hello"}}}, nil, func(string) error { cancel(); return nil }, Options{Standby: standby})
	standby.Close()
	if standby.plain.take() != nil {
		t.Fatal("standby still available after cancellation")
	}
	if text.Final != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("hung peer returned %+v, %v", text, err)
	}
}

func (s *session) play(text string) (string, error) {
	join := s.startReader()
	defer join()
	defer func() { _ = s.in.Close() }()
	if err := s.initialize(); err != nil {
		return "", err
	}
	return s.runTurn(text)
}

func exchange(frames string) (string, string, error) {
	var out strings.Builder
	s := session{in: io.NopCloser(strings.NewReader(frames)), out: &out}
	text, err := s.play("private conversation")
	return text, out.String(), err
}

func TestCheckSettingsBeforeSendingHistory(t *testing.T) {
	for old, bad := range map[string]string{
		"0.177.1":                 "0.177.2",
		`"code_mode":false`:       `"code_mode":true`,
		`"shell_tool":false`:      `"shell_tool":true`,
		`"web_search":"disabled"`: `"web_search":"cached"`,
		`"type":"chatgpt"`:        `"type":"apiKey"`,
		`"ephemeral":true`:        `"ephemeral":false`,
		`"networkAccess":false`:   `"networkAccess":true`,
		"untrusted":               "never",
		`"instructionSources":[]`: `"instructionSources":["file"]`,
	} {
		got, sent, err := exchange(strings.ReplaceAll(prelude, old, bad) + start + answer + end)
		if got != "" || err == nil || strings.Contains(sent, "private conversation") {
			t.Errorf("accepted %s: %q, %v", bad, got, err)
		}
	}
}

func TestTurn(t *testing.T) {
	for _, phase := range []string{`"final_answer"`, "null"} {
		got, _, err := exchange(prelude + start + strings.ReplaceAll(answer, `"final_answer"`, phase) + end)
		if err != nil || got != "Hello!" {
			t.Errorf("phase %s: %q, %v", phase, got, err)
		}
	}
	for name, events := range map[string]string{
		"missing":             start + end,
		"no completion":       start + answer,
		"duplicate":           start + answer + answer + end,
		"different turn":      start + strings.ReplaceAll(answer, `"v"`, `"other"`) + end,
		"different thread":    start + answer + strings.ReplaceAll(end, `"t"`, `"other"`),
		"early turn mismatch": strings.Replace(start, `"v"`, `"other"`, 1) + answer + end,
		"interrupted":         start + answer + strings.ReplaceAll(end, `"completed"`, `"interrupted"`),
		"error":               start + answer + strings.ReplaceAll(end, "null", `{"message":"private"}`),
		"unexpected activity": start + strings.ReplaceAll(answer, "agentMessage", "commandExecution") + end,
		"moderated":           start + strings.ReplaceAll(answer, `"phase"`, `"moderation":{"moderated":true},"phase"`) + end,
		"NUL":                 start + strings.ReplaceAll(answer, "Hello!", `A\u0000B`) + end,
		"large":               start + strings.ReplaceAll(answer, "Hello!", strings.Repeat("x", 32<<10+1)) + end,
		"malformed":           start + "{oops\n" + answer + end,
		"RPC error":           `{"id":5,"error":{"message":"private"}}` + "\n" + start + answer + end,
	} {
		got, _, err := exchange(prelude + events)
		if err == nil || got != "" || strings.Contains(err.Error(), "private") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestServerRequestsAreDenied(t *testing.T) {
	for method, want := range map[string]string{
		"item/commandExecution/requestApproval": `"decision":"decline"`,
		"item/fileChange/requestApproval":       `"decision":"decline"`,
		"item/tool/call":                        `"success":false`,
		"item/permissions/requestApproval":      `"permissions":{}`,
		"other":                                 `"code":-32601`,
	} {
		got, sent, err := exchange(prelude + start + `{"id":"x","method":"` + method + `","params":{}}` + "\n" + answer + end)
		if err == nil || got != "" || !strings.Contains(sent, want) || !strings.Contains(sent, `"id":"x"`) {
			t.Errorf("%s: %q, %v", method, got, err)
		}
	}
}

func TestTranscriptBounds(t *testing.T) {
	owner := turn.Line{Author: "owner", Body: "hello"}
	full := slices.Repeat([]turn.Line{owner}, 33)
	if _, err := transcript(full, 16<<10); err != nil {
		t.Fatal("valid full history rejected", err)
	}
	for _, bad := range [][]turn.Line{
		nil, append(full, owner), {{Author: "memory", Body: `["I live in Zurich"]`}, owner}, {{Author: "owner", Body: " "}}, {{Author: "owner", Body: "x\x00y"}}, {{Author: "owner", Body: "\xff"}},
		{{Author: "assistant", Body: "oops"}}, {{Author: "system", Body: "bad"}, {Author: "owner", Body: "ok"}},
		{{Author: "owner", Body: strings.Repeat("a", 16<<10+1)}},
		{{Author: "assistant", Body: strings.Repeat("a", 64<<10)}, {Author: "owner", Body: "a"}},
	} {
		if _, err := transcript(bad, 16<<10); err == nil {
			t.Errorf("accepted invalid transcript with %d lines", len(bad))
		}
	}
}

func TestStreamingEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, events, preview string
		fail                  bool
	}{
		{"answer", finalOpened + finalDelta + strings.Replace(finalDelta, "Hel", "lo!", 1), "Hello!", false},
		{"commentary", strings.Replace(finalOpened, "final_answer", "commentary", 1) + finalDelta, "", false},
		{"unknown phase", strings.Replace(finalOpened, `"final_answer"`, "null", 1) + finalDelta, "", false},
		{"other item", finalOpened + strings.Replace(finalDelta, `"c"`, `"d"`, 1), "", false},
		{"reasoning", finalOpened + strings.Replace(finalDelta, "agentMessage/delta", "reasoning/textDelta", 1), "", false},
		{"other thread", finalOpened + strings.Replace(finalDelta, `"t"`, `"bad"`, 1), "", true},
		{"hidden", strings.Replace(finalOpened, `"phase":`, `"moderation":{"display":{"mode":"hide"}},"phase":`, 1) + finalDelta, "", true},
		{"oversize", finalOpened + strings.Replace(finalDelta, "Hel", strings.Repeat("x", 32769), 1), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, preview strings.Builder
			s := session{in: io.NopCloser(strings.NewReader(prelude + start + tc.events + answer + end)), out: &out,
				emit: func(delta string) error { preview.WriteString(delta); return nil }}
			got, err := s.play("test")
			if (err != nil) != tc.fail || (!tc.fail && got != "Hello!") || preview.String() != tc.preview {
				t.Fatalf("answer %q, preview %q, error %v", got, preview.String(), err)
			}
		})
	}
}

func TestFileInput(t *testing.T) {
	var output strings.Builder
	file := &turn.Attachment{Name: "room.jpg", JPEG: []byte{255, 216, 255}}
	s := session{file: file, interactive: true, in: io.NopCloser(strings.NewReader(prelude + start + answer + end)), out: &output}
	if _, err := s.play("Look at this photo"); err != nil {
		t.Fatal(err)
	}
	data := output.String()
	if !strings.Contains(data, "data:image/jpeg;base64,/9j/") || !strings.Contains(data, "room.jpg") || strings.Count(data, "data:image/") != 1 {
		t.Fatal("image missing from turn input")
	}
	if _, err := Run(t.Context(), turn.Request{File: file, Connector: true, History: []turn.Line{{Author: "owner", Body: "read"}}}, nil, nil, Options{}); err == nil || !strings.Contains(err.Error(), "attachment") {
		t.Fatal("leaked image", err)
	}
}

func TestInteractiveTier(t *testing.T) {
	var output strings.Builder
	s := session{interactive: true, in: io.NopCloser(strings.NewReader(prelude + start + answer + end)), out: &output}
	if _, err := s.play("Hello"); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(output.String()), "\n") {
		var rpc struct {
			Method string `json:"method"`
			Params object `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &rpc); err != nil {
			t.Fatal(err)
		}
		if (rpc.Method == "turn/start") != (rpc.Params["serviceTierForTurn"] == "priority") || rpc.Params["serviceTier"] != nil {
			t.Fatal("wrong interactive tier", line)
		}
	}
}

func TestResearchSites(t *testing.T) {
	live := strings.NewReplacer(`"web_search":"disabled"`, `"web_search":"live"`, `"code_mode_host":false`, `"code_mode_host":true`).Replace(prelude)
	events := ""
	for _, action := range []string{
		`{"type":"search","query":"weather","url":"https://candidate.test"}`,
		`{"type":"search","queries":["weather","Tokyo weather","春の天気"]}`,
		`{"type":"openPage","url":"https://Rail.test/path?q=private"}`,
		`{"type":"findInPage","url":"https://rail.test/times","pattern":"private"}`,
		`{"type":"openPage","url":"https://name@restricted.test"}`,
		`{"type":"openPage","url":"http://127.0.0.1"}`,
		`{"type":"findInPage","url":"https://weather.test/day"}`,
	} {
		events += `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"webSearch","id":"web","action":` + action + `}}}` + "\n"
	}
	in := live + start + events + strings.Replace(answer, "Hello!", `Train\nhttps://citation.test/train`, 1) + end
	var reported, queries []string
	s := session{research: true, started: time.Now(), search: func(q []string) { queries = append(queries, q...) }, in: io.NopCloser(strings.NewReader(in)), out: &bytes.Buffer{}, visit: func(host string) { reported = append(reported, host) }}
	if _, err := s.play("Trains"); err != nil || !slices.Equal(queries, []string{"weather", "Tokyo weather", "春の天気"}) || !slices.Equal(s.queries, queries) || !slices.Equal(reported, []string{"rail.test", "weather.test"}) || !slices.Equal(reported, s.sites) {
		t.Fatal(err, reported, s.sites)
	}
	var names []string
	for _, step := range s.steps {
		if !step.Valid() {
			t.Fatal("unexpected trace label", step)
		}
		if step.Kind == "web" {
			names = append(names, step.Name)
		}
	}
	if !slices.Equal(names, []string{"web_search", "web_search", "open_page", "find_in_page", "open_page", "open_page", "find_in_page"}) {
		t.Fatal(names)
	}
}

func TestResearchIsolation(t *testing.T) {
	web := `{"method":"item/completed","params":{"threadId":"t","turnId":"v","item":{"type":"webSearch","id":"web"}}}` + "\n"
	live := strings.NewReplacer(`"web_search":"disabled"`, `"web_search":"live"`, `"code_mode_host":false`, `"code_mode_host":true`).Replace(prelude)
	for _, tc := range []struct {
		research             bool
		config, events, body string
		ok                   bool
	}{
		{true, live, web, `Train\nhttps://example.org/train`, true},
		{true, live, "", "NO_UPDATE", true},
		{true, live, "", `Train\nhttps://example.org/train`, false},
		{true, live, web, "Train", false},
		{true, live, web, `Train\nhttps://a@b.com`, false},
		{false, prelude, web, "Train", false},
		{false, live, "", "Train", false},
		{true, prelude, "", "NO_UPDATE", false},
	} {
		var out bytes.Buffer
		in := tc.config + start + tc.events + strings.Replace(answer, "Hello!", tc.body, 1) + end
		s := session{research: tc.research, in: io.NopCloser(strings.NewReader(in)), out: &out}
		if _, err := s.play("Trains"); (err == nil) != tc.ok || strings.Contains(out.String(), "dynamicTools") {
			t.Fatalf("%t %s: %v", tc.research, tc.body, err)
		}
	}
}

// Untrusted conversation text must never become part of the fixed base.
// Owner guidance cannot cross into scheduled work or shared role prompts.
func TestBaseInstructionScope(t *testing.T) {
	const owner = "fixture text belonging to the owner"
	for _, tc := range []struct {
		name    string
		request turn.Request
		want    string
	}{
		{"chat", turn.Request{Role: turn.Pip, Interactive: true, Tools: true}, "chat"},
		{"topic file", turn.Request{Role: turn.Robin, Interactive: true, Tools: true, File: &turn.Attachment{Text: owner}}, "chat"},
		{"router", turn.Request{Role: turn.Wren, Connector: true, Stage: turn.Route}, "classifier"},
		{"scheduled", turn.Request{Role: turn.Robin}, ""},
		{"private", turn.Request{Role: turn.Kite, Private: true}, "analysis"},
		{"review", turn.Request{Role: turn.Robin, Review: true}, "analysis"},
		{"investigate", turn.Request{Role: turn.Kite, Connector: true, Stage: turn.Investigate}, "analysis"},
		{"handoff", turn.Request{Role: turn.Pip, Interactive: true, Callback: "wake_parent"}, ""},
		{"public", turn.Request{Role: turn.Kite, Research: true}, ""},
	} {
		tc.request.History = []turn.Line{{Author: "owner", Body: owner}}
		s := newSession(tc.request, Options{})
		p, err := s.threadParams(owner)
		if err != nil {
			t.Fatal(tc.name, err)
		}
		base, _ := p["baseInstructions"].(string)
		got := ""
		switch {
		case base != "" && base == chatBase:
			got = "chat"
		case base != "" && base == analysisBase:
			got = "analysis"
		case base != "":
			got = "classifier"
		}
		if got != tc.want || strings.Contains(base, owner) {
			t.Errorf("%s: unexpected base instruction scope %q", tc.name, got)
		}
		wantTools := tc.request.Tools || tc.request.Stage == turn.Investigate
		if s.metrics.ContextBytes != len(owner) || s.metrics.InstructionBytes == 0 || (s.metrics.ToolBytes > 0) != wantTools {
			t.Errorf("%s: invalid prompt metrics %+v", tc.name, s.metrics)
		}
	}
}

func BenchmarkRoutingExchange(b *testing.B) {
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + answer + end
	var size int
	for b.Loop() {
		var output strings.Builder
		s := session{in: io.NopCloser(strings.NewReader(input)), out: &output, connector: true, stage: turn.Route,
			memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"delivery"}},
			recall: func(turn.MemoryQuery) (turn.MemoryPage, error) { return turn.MemoryPage{}, nil }}
		if _, err := s.play(`{"source":"homeassistant","items":[{"id":"one","text":"20.1 C"}]}`); err != nil {
			b.Fatal(err)
		}
		size = output.Len()
	}
	b.ReportMetric(float64(size), "wire-B/op")
}

func BenchmarkInferenceExchange(b *testing.B) {
	input := strings.Replace(prelude, `"code_mode_host":false`, `"code_mode_host":true`, 1) + start + answer + end
	for b.Loop() {
		var output strings.Builder
		s := session{in: io.NopCloser(strings.NewReader(input)), out: &output, tools: true}
		if _, err := s.play("Hello"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRefusalBeforeWork(t *testing.T) {
	const overloaded = `{"threadId":"t","turnId":"a","error":{"codexErrorInfo":"serverOverloaded"},"willRetry":false}`
	for _, tc := range []struct {
		name, data string
		read       bool
		refused    bool
	}{
		{"capacity", overloaded, false, true},
		{"already called", overloaded, true, false},
		{"lost connection", strings.Replace(overloaded, "serverOverloaded", "internalServerError", 1), false, false},
		{"other turn", strings.Replace(overloaded, `"a"`, `"b"`, 1), false, false},
	} {
		s := session{threadID: "t", turnID: "a"}
		if tc.read {
			s.calls = map[string]bool{"observed": true}
		}
		err := s.notify(frame{Method: "error", Params: []byte(tc.data)})
		if err == nil || errors.Is(err, turn.ErrOverloaded) != tc.refused {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	s := session{threadID: "t", turnID: "a"}
	if err := s.notify(frame{Method: "error", Params: []byte(strings.Replace(overloaded, "false", "true", 1))}); err != nil || s.metrics.ProviderRetries != 1 || s.phase != turn.Retrying {
		t.Fatal("provider retry started another attempt", err)
	}
}
