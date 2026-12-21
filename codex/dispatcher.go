// Package codex exercises an offline subset of the app-server JSONL protocol.
package codex

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"waddleby.local/waddleby/contracts"
)

type object = map[string]any

type envelope struct {
	ID     jsontext.Value `json:"id"`
	Method string         `json:"method"`
	Params jsontext.Value `json:"params"`
	Result jsontext.Value `json:"result"`
	Error  jsontext.Value `json:"error"`
}

type session struct {
	in               *bufio.Scanner
	out              io.Writer
	observe          bool
	interrupted      bool
	threadID, turnID string
	tokens           *int
	proposals        map[string]string
}

func (s *session) send(message object) error {
	b, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = s.out.Write(append(b, '\n'))
	return err
}

func (s *session) read() (envelope, error) {
	var e envelope
	if !s.in.Scan() {
		if err := s.in.Err(); err != nil {
			return e, err
		}
		return e, io.ErrUnexpectedEOF
	}
	if err := json.Unmarshal(s.in.Bytes(), &e, json.RejectUnknownMembers(true)); err != nil {
		return e, errors.New("invalid JSONL frame")
	}
	return e, nil
}

func (s *session) request(id int, method string, params object, result any) error {
	if err := s.send(object{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	e, err := s.read()
	if err != nil {
		return err
	}
	if string(e.ID) != strconv.Itoa(id) || e.Method != "" || e.Error != nil || e.Result.Kind() != '{' || json.Unmarshal(e.Result, result) != nil {
		return fmt.Errorf("unexpected response to %s", method)
	}
	return nil
}

// Assess launches only the sibling fixture peer. No user environment is forwarded.
func Assess(ctx context.Context, input string) (Assessment, error) {
	exe, err := os.Executable()
	if err != nil {
		return Assessment{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return new(session).run(ctx, exec.CommandContext(ctx, filepath.Join(filepath.Dir(exe), "fixture-peer")), input)
}

func (s *session) run(ctx context.Context, cmd *exec.Cmd, input string) (Assessment, error) {
	if input == "" || !utf8.ValidString(input) || utf8.RuneCountInString(input) > 2000 {
		return Assessment{}, errors.New("invalid fixture input")
	}
	cmd.Env = []string{}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Assessment{}, err
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Assessment{}, err
	}
	defer func() { _ = stdout.Close() }()
	if err = cmd.Start(); err != nil {
		return Assessment{}, err
	}
	s.out = stdin
	s.in = bufio.NewScanner(stdout)
	s.in.Buffer(nil, (1<<20)+1)
	s.proposals = make(map[string]string)
	a, err := s.exchange(input)
	if err != nil {
		ctxErr := ctx.Err()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ctxErr != nil {
			return Assessment{}, ctxErr
		}
		return Assessment{}, err
	}
	_ = stdin.Close()
	if err = cmd.Wait(); err != nil {
		return Assessment{}, fmt.Errorf("fixture peer: %w", err)
	}
	return a, nil
}

var wakeSpec = sync.OnceValues(func() (object, error) {
	var tools []struct {
		Spec object `json:"spec"`
	}
	if err := json.Unmarshal([]byte(contracts.Tools), &tools); err != nil {
		return nil, err
	}
	for _, tool := range tools {
		if tool.Spec["name"] == "suggest_wake" {
			return tool.Spec, nil
		}
	}
	return nil, errors.New("missing wake tool")
})

func (s *session) exchange(input string) (Assessment, error) {
	var init struct {
		UserAgent string `json:"userAgent"`
	}
	if err := s.request(1, "initialize", object{
		"clientInfo":   object{"name": "assistant_worker", "title": "Assistant", "version": contracts.Version},
		"capabilities": object{"experimentalApi": s.observe, "requestAttestation": false},
	}, &init); err != nil {
		return Assessment{}, err
	}
	if init.UserAgent != "codex/"+contracts.CodexVersion() {
		return Assessment{}, errors.New("unexpected fixture peer version")
	}
	if err := s.send(object{"method": "initialized"}); err != nil {
		return Assessment{}, err
	}
	var quota struct {
		Limits fixtureLimits `json:"rateLimits"`
	}
	if err := s.request(4, "account/rateLimits/read", object{}, &quota); err != nil {
		return Assessment{}, err
	}
	if !quota.Limits.allowsBackground() {
		return Assessment{}, errors.New("fixture quota unavailable")
	}

	params := object{"ephemeral": true, "cwd": "/work", "sandbox": "read-only", "approvalPolicy": "untrusted",
		"developerInstructions": "Report findings privately. Keep the assessment neutral and brief."}
	if s.observe {
		spec, err := wakeSpec()
		if err != nil {
			return Assessment{}, err
		}
		params["dynamicTools"] = []object{spec}
	}
	var state struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Sandbox  object `json:"sandbox"`
		CWD      string `json:"cwd"`
		Approval string `json:"approvalPolicy"`
	}
	if err := s.request(2, "thread/start", params, &state); err != nil {
		return Assessment{}, err
	}
	if state.Thread.ID == "" || state.Sandbox["type"] != "readOnly" || state.Sandbox["networkAccess"] != false ||
		state.CWD != "/work" || state.Approval != "untrusted" {
		return Assessment{}, errors.New("unsafe thread settings")
	}
	s.threadID = state.Thread.ID
	var start struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := s.request(3, "turn/start", object{
		"threadId": s.threadID, "input": []object{{"type": "text", "text": input, "text_elements": []object{}}},
		"sandboxPolicy": object{"type": "readOnly", "networkAccess": false}, "outputSchema": jsontext.Value(contracts.AssessmentSchema),
	}, &start); err != nil {
		return Assessment{}, err
	}
	s.turnID = start.Turn.ID
	if s.turnID == "" {
		return Assessment{}, errors.New("missing turn ID")
	}
	if s.interrupted {
		if err := s.request(5, "turn/interrupt", object{"threadId": s.threadID, "turnId": s.turnID}, &object{}); err != nil {
			return Assessment{}, err
		}
	}
	return s.finish()
}

func (s *session) finish() (Assessment, error) {
	var answer *string
	for {
		e, err := s.read()
		if err != nil {
			return Assessment{}, err
		}
		var p object
		if json.Unmarshal(e.Params, &p) != nil || p["threadId"] != s.threadID || e.Result != nil || e.Error != nil {
			return Assessment{}, errors.New("unexpected thread or envelope")
		}
		if e.Method == "turn/completed" && e.ID == nil {
			turn, _ := p["turn"].(object)
			if turn["id"] != s.turnID || turn["status"] != "completed" || turn["error"] != nil || s.interrupted || answer == nil || s.tokens == nil {
				return Assessment{}, errors.New("incomplete turn")
			}
			return parseAssessment([]byte(*answer))
		}
		if p["turnId"] != s.turnID {
			return Assessment{}, errors.New("unexpected turn")
		}
		if e.ID != nil {
			if err := s.reply(e, p); err != nil {
				return Assessment{}, err
			}
			continue
		}
		switch e.Method {
		case "item/agentMessage/delta":
			continue
		case "item/completed":
			item, _ := p["item"].(object)
			if item["type"] != "agentMessage" || item["phase"] == "commentary" {
				continue
			}
			text, ok := item["text"].(string)
			if !ok || answer != nil || (item["phase"] != nil && item["phase"] != "final_answer") {
				return Assessment{}, errors.New("ambiguous answer")
			}
			answer = &text
		case "thread/tokenUsage/updated":
			var usage struct {
				Usage struct {
					Total struct {
						Tokens *int `json:"totalTokens"`
					} `json:"total"`
				} `json:"tokenUsage"`
			}
			if json.Unmarshal(e.Params, &usage) != nil || usage.Usage.Total.Tokens == nil || *usage.Usage.Total.Tokens < 0 {
				return Assessment{}, errors.New("invalid token usage")
			}
			s.tokens = usage.Usage.Total.Tokens
		default:
			return Assessment{}, errors.New("unexpected notification")
		}
	}
}

func (s *session) reply(e envelope, p object) error {
	msg := object{"id": e.ID}
	switch e.Method {
	case "item/tool/call":
		args, _ := p["arguments"].(object)
		key, _ := p["callId"].(string)
		// Only this prerecorded proposal is accepted. Nothing is scheduled.
		const wake = "2026-12-14T08:00:00Z"
		if s.observe && key != "" && p["namespace"] == nil && p["tool"] == "suggest_wake" &&
			len(args) == 2 && args["at"] == wake && args["reason"] == "Check supplier response" {
			s.proposals[key] = wake
			msg["result"] = object{"success": true, "contentItems": []object{{"type": "inputText", "text": `{"queued":true}`}}}
			return s.send(msg)
		}
		msg["result"] = object{"success": false, "contentItems": []object{}}
	case "item/fileChange/requestApproval", "item/commandExecution/requestApproval":
		msg["result"] = object{"decision": "decline"}
	case "item/permissions/requestApproval":
		msg["result"] = object{"permissions": object{}, "scope": "turn"}
	default:
		msg["error"] = object{"code": -32601, "message": "Unsupported method"}
	}
	if err := s.send(msg); err != nil {
		return err
	}
	return errors.New("unexpected server request")
}

// The offline peer supplies a single quota bucket. Its secondary window is optional.
type fixtureLimits struct {
	Primary   usageWindow  `json:"primary"`
	Secondary *usageWindow `json:"secondary"`
}

type usageWindow struct {
	Used *int `json:"usedPercent"`
}

func (l fixtureLimits) allowsBackground() bool {
	const pauseAt = 60
	available := func(w usageWindow) bool {
		return w.Used != nil && *w.Used >= 0 && *w.Used < pauseAt
	}
	return available(l.Primary) && (l.Secondary == nil || available(*l.Secondary))
}
