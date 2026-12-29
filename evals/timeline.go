package evals

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

// A timeline starts from a blank, in-memory owner on every trial. Fixtures
// supply external observations. Only actual successful replies and local
// constraints and unambiguous records pass to the next step. There is no connector executor.
type conversation struct {
	topic   string
	lines   []turn.Line
	limits  agenttools.Constraints
	records []turn.SnapshotItem
}

type timeline map[string]*conversation

func (c scenario) validate() error {
	if c.Mode != "timeline" {
		if len(c.Steps) > 0 || strings.TrimSpace(c.Owner) == "" || c.Want.Proposals == nil || strings.TrimSpace(c.Replay.Reply) == "" {
			return errors.New("a turn requires owner, replay.reply and explicit want.proposals")
		}
		_, err := c.request()
		return err
	}
	if len(c.Steps) < 2 || c.Owner != "" || c.At != "" || c.Replay.Reply != "" || c.Want.Proposals != nil || c.Workspace != nil || c.Attachment != nil || len(c.Context)+len(c.Pages)+len(c.Replay.Calls) > 0 {
		return errors.New("a timeline needs at least two self-contained steps")
	}
	var previous time.Time
	seen := map[string]bool{}
	for _, step := range c.Steps {
		at, err := time.Parse(time.RFC3339, step.At)
		if err != nil || !at.After(previous) || step.ID == "" || seen[step.ID] || step.Mode == "timeline" {
			return errors.New("timeline steps require unique ids and increasing RFC3339 timestamps")
		}
		if err := step.validate(); err != nil {
			return fmt.Errorf("%s: %w", step.ID, err)
		}
		previous = at
		seen[step.ID] = true
	}
	return nil
}

func (t timeline) prepare(c scenario) (turn.Request, *conversation, error) {
	at, err := time.Parse(time.RFC3339, c.At)
	if err != nil {
		return turn.Request{}, nil, err
	}
	var state *conversation
	if c.Mode == "main" || c.Mode == "topic" {
		view := map[string]any{}
		if c.Workspace != nil {
			if err = json.Unmarshal(c.Workspace, &view); err != nil || view == nil {
				return turn.Request{}, nil, errors.New("invalid workspace")
			}
		}
		topic, _ := view["currentTopic"].(string)
		if c.Mode == "main" {
			topic = "Main Chat"
		}
		if topic == "" || c.Mode == "topic" && topic == "Main Chat" {
			return turn.Request{}, nil, errors.New("timeline needs a topic id")
		}
		state = t[topic]
		if state == nil {
			state = &conversation{topic: topic}
			t[topic] = state
		}
		view["currentTopic"], view["now"] = topic, c.At
		if len(state.records) > 0 {
			c.Pages = maps.Clone(c.Pages)
			if c.Pages == nil {
				c.Pages = make(map[string][]turn.SnapshotItem)
			}
			c.Pages["records"] = slices.Concat(state.records, c.Pages["records"])
		}
		if state.limits != (agenttools.Constraints{}) {
			view["projectLimits"] = state.limits
		}
		c.Workspace, err = json.Marshal(view, json.Deterministic(true))
	} else {
		var data map[string]any
		if err = json.Unmarshal([]byte(c.Owner), &data); err != nil || data == nil {
			return turn.Request{}, nil, errors.New("background step requires a JSON object")
		}
		field := "now"
		if c.Mode == "critical" || c.Mode == "route" || c.Mode == "investigate" {
			field = "localTime"
		}
		data[field] = c.At
		var b []byte
		b, err = json.Marshal(data, json.Deterministic(true))
		c.Owner = string(b)
	}
	if err != nil {
		return turn.Request{}, nil, err
	}
	r, err := c.request()
	if err != nil {
		return r, nil, err
	}
	r.AsOf = at
	if state != nil {
		// Match the server's 15 exchange window. Never clip half an exchange.
		history := state.lines
		left := (64 << 10) - len(c.Workspace) - len(c.Owner)
		i := len(history)
		for i >= 2 && len(history)-i < 30 {
			left -= len(history[i-1].Body) + len(history[i-2].Body)
			if left < 0 {
				break
			}
			i -= 2
		}
		r.History = append(append(r.History[:1:1], history[i:]...), r.History[1])
	}
	return r, state, nil
}

func (c *conversation) remember(owner string, a turn.Answer) error {
	c.lines = append(c.lines, turn.Line{Author: "owner", Body: owner}, turn.Line{Author: "assistant", Body: a.Final})
	for index, p := range a.Proposals {
		if p.Target != "" && p.Target != c.topic {
			continue
		}
		if p.Tool == "set_constraints" && p.Limits != nil {
			c.limits.Apply(*p.Limits)
		}
		if p.Tool != "capture_record" || p.Record == nil || p.Record.Question != "" {
			continue
		}
		r := *p.Record
		c.records = slices.DeleteFunc(c.records, func(item turn.SnapshotItem) bool { return item.ID == r.Previous })
		r.Quotes, r.Previous, r.Expense, r.Task, r.Commitment = nil, "", "", "", ""
		body, err := json.Marshal(r)
		if err != nil {
			return err
		}
		id := fmt.Sprintf("ffffffff-ffff-4fff-8fff-%08d%04d", len(c.lines), index)
		c.records = append([]turn.SnapshotItem{{ID: id, State: string(body)}}, c.records...)
	}
	return nil
}

// Count proposed interruptions at the model boundary. Actual push delivery
// is decided later by the worker and belongs in the integration tests.
func (item *result) interruptions(mode string, a turn.Answer) int {
	n := 0
	for _, p := range a.Proposals {
		switch p.Tool {
		case "ask_feedback":
			n++
		case "create_topic":
			if p.Background == "ask" {
				n++
			}
		case "capture_record":
			if p.Record != nil && p.Record.Question != "" {
				n++
			}
		}
	}
	switch mode {
	case "critical", "route", "investigate":
		var resp struct {
			Decisions []struct {
				Decision string `json:"decision"`
			} `json:"decisions"`
		}
		if json.Unmarshal([]byte(a.Final), &resp) == nil {
			for _, d := range resp.Decisions {
				switch d.Decision {
				case "silent", "remember", "forward", "background", "notify", "urgent", "investigate":
					item.Decisions = append(item.Decisions, d.Decision)
				default:
					item.Decisions = append(item.Decisions, "invalid")
				}
				if d.Decision == "notify" || d.Decision == "urgent" {
					n++
				}
			}
		}
	case "review":
		var draft struct {
			Task  string `json:"prepare"`
			Draft string `json:"draft"`
		}
		if json.Unmarshal([]byte(a.Final), &draft) == nil && draft.Task != "" && draft.Draft != "" {
			break
		}
		var wait struct {
			Deadline string    `json:"deadline"`
			At       time.Time `json:"revisitAt"`
		}
		if json.Unmarshal([]byte(a.Final), &wait) == nil && wait.Deadline != "" && !wait.At.IsZero() {
			break
		}
		if strings.TrimSpace(a.Final) != "NO_UPDATE" {
			n++
		}
	case "private":
		var resp struct {
			Action string `json:"action"`
		}
		if json.Unmarshal([]byte(a.Final), &resp) == nil && resp.Action == "ask_owner" {
			n++
		}
	}
	return n
}

func (cfg Config) evaluate(ctx context.Context, c scenario, trial int) (result, error) {
	item := result{ID: c.ID, Trial: trial}
	if c.Mode != "timeline" {
		r, err := c.request()
		if err != nil {
			item.Failures = []string{"invalid input"}
			return item, err
		}
		_, err = cfg.execute(ctx, c, r, &item)
		return item, err
	}
	history := timeline{}
	research := map[string]bool{}
	for _, step := range c.Steps {
		r, state, err := history.prepare(step)
		if err != nil {
			item.Failures = []string{step.ID + ": invalid input"}
			return item, err
		}
		part := result{ID: step.ID, Trial: trial, At: step.At}
		a, err := cfg.execute(ctx, step, r, &part)
		// A repeated brief is a signal for inspection, not a failure by itself.
		if state != nil {
			for _, p := range a.Proposals {
				if p.Tool == "research_topic" || p.Tool == "start_worker" || p.Tool == "review_together" {
					key := state.topic + "\x00" + p.Target + "\x00" + p.Tool + "\x00" + strings.Join(strings.Fields(strings.ToLower(p.Detail)), " ")
					if research[key] {
						part.Duplicates++
					}
					research[key] = true
				}
			}
		}
		item.Steps = append(item.Steps, part)
		item.Latency += part.Latency
		item.Metrics.ModelRounds += part.Metrics.ModelRounds
		item.Metrics.ContextBytes += part.Metrics.ContextBytes
		item.Metrics.InstructionBytes += part.Metrics.InstructionBytes
		item.Metrics.ToolBytes += part.Metrics.ToolBytes
		item.Metrics.Reads += part.Metrics.Reads
		item.Metrics.ContextReads += part.Metrics.ContextReads
		item.Metrics.MemoryReads += part.Metrics.MemoryReads
		item.Metrics.MemorySearches += part.Metrics.MemorySearches
		item.Metrics.Searches += part.Metrics.Searches
		item.Metrics.ProviderRetries += part.Metrics.ProviderRetries
		item.Trace.ReadBytes += part.Trace.ReadBytes
		item.Trace.Calls = append(item.Trace.Calls, part.Trace.Calls...)
		item.Trace.Rejected = append(item.Trace.Rejected, part.Trace.Rejected...)
		item.Metrics.Tokens += part.Metrics.Tokens
		item.Metrics.Input += part.Metrics.Input
		item.Metrics.Cached += part.Metrics.Cached
		item.Metrics.Output += part.Metrics.Output
		item.Interruptions += part.Interruptions
		item.ExtraActions += part.ExtraActions
		if err != nil || len(part.Failures) > 0 {
			for _, reason := range part.Failures {
				item.Failures = append(item.Failures, step.ID+": "+reason)
			}
			return item, err
		}
		if state != nil {
			if err := state.remember(step.Owner, a); err != nil {
				return item, err
			}
		}
	}
	if n := c.Want.Interruptions; n != nil && *n != item.Interruptions {
		item.Failures = append(item.Failures, "interruption count")
	}
	return item, nil
}

func (cfg Config) execute(ctx context.Context, c scenario, r turn.Request, item *result) (turn.Answer, error) {
	if err := ctx.Err(); err != nil {
		item.Failures = []string{"trial interrupted"}
		return turn.Answer{}, err
	}
	var actions []homeAction
	if c.Apps != nil {
		at, err := time.Parse(time.RFC3339, c.At)
		if err != nil || !r.Interactive {
			return turn.Answer{}, errApps
		}
		var home func(turn.ToolQuery) (string, error)
		if c.Home != nil {
			if home, err = c.Home.invoke(c.Pages["homeassistant"], &actions); err != nil {
				return turn.Answer{}, err
			}
		}
		if r.Invoke, err = c.Apps.invoke(at, home, &actions); err != nil {
			return turn.Answer{}, err
		}
		r.MCP, r.AsOf = true, at
	} else if c.Home != nil {
		devices := c.Pages["homeassistant"]
		if !r.Interactive || len(devices) == 0 {
			return turn.Answer{}, errHome
		}
		invoke, err := c.Home.invoke(devices, &actions)
		if err != nil {
			return turn.Answer{}, err
		}
		r.MCP, r.Invoke = true, invoke
	}
	if c.Outdoors != nil {
		if !r.Interactive || c.Home != nil || c.Calendar != nil {
			return turn.Answer{}, errors.New("fictional weather and maps need an interactive chat and no other connected tools")
		}
		r.MCP, r.Invoke = true, c.Outdoors.invoke
	}
	if c.Coding != nil {
		if !r.Interactive || c.Home != nil || c.Calendar != nil || c.Outdoors != nil {
			return turn.Answer{}, errors.New("fictional coding threads need an interactive chat and no other connected tools")
		}
		r.MCP, r.Invoke = true, c.Coding.invoke
	}
	if c.Calendar != nil {
		at, err := time.Parse(time.RFC3339, c.At)
		if err != nil || !r.Interactive || c.Home != nil {
			return turn.Answer{}, errors.New("a fictional calendar needs an interactive chat, a time and no other connected tools")
		}
		r.MCP, r.Invoke = true, c.Calendar.invoke(at)
	}
	if c.Comments != nil {
		if !r.Interactive || r.Invoke != nil {
			return turn.Answer{}, errComments
		}
		r.MCP, r.Invoke = true, c.Comments.invoke(&actions)
	}
	if c.Invites != nil {
		at, err := time.Parse(time.RFC3339, c.At)
		if err != nil || !r.Interactive || r.Invoke != nil {
			return turn.Answer{}, errInvites
		}
		r.MCP, r.Invoke = true, c.Invites.invoke(at, &actions)
	}
	if c.Household != nil {
		if err := c.Household.connect(c, &r, &actions); err != nil {
			return turn.Answer{}, err
		}
	}
	if slices.Contains(c.Fail, "accounts") && r.Invoke != nil {
		r.Invoke = func(turn.ToolQuery) (string, error) { return "", errDown }
	}
	if c.Site != nil {
		c.Site = c.Site.open()
		r.Act = c.Site.act
	}
	var asked []robinCall
	if c.Robin != nil && c.Robin.Kind != robinReviewKind {
		r.Invoke = c.Robin.invoke(&asked)
	}
	start := time.Now()
	var a turn.Answer
	var err error
	if c.Site != nil && c.Site.Real != nil {
		var ask func(turn.Request) (turn.Answer, error)
		if cfg.Live {
			ask = func(r turn.Request) (turn.Answer, error) {
				return cfg.Provider(ctx, r, nil, nil, inference.Options{Profiles: cfg.Profiles, Skills: cfg.Skills, Trace: &item.Trace, Use: cfg.Use})
			}
		}
		a, c.Site.acts, err = c.Site.Real.play(ctx, r, ask)
	} else if cfg.Live {
		var emit func(string) error
		var first *int64
		if r.Interactive {
			emit = func(delta string) error {
				if first == nil && delta != "" {
					ms := time.Since(start).Milliseconds()
					first = &ms
				}
				return nil
			}
		}
		opts := inference.Options{Profiles: cfg.Profiles, Skills: cfg.Skills, Trace: &item.Trace, LookUp: c.lookUp(), Use: cfg.Use}
		if c.Sources != nil {
			opts.Web = c.Sources.read
			if c.Mode == "quick" {
				// Every page in its saved order. A search by words would hide a
				// page in another language.
				opts.Web = func(action, value string) string {
					if action == "search" {
						action = "list"
					}
					return c.Sources.read(action, value)
				}
			}
		}
		if cfg.Saved && opts.LookUp == nil && r.Interactive {
			opts.LookUp = nothingFound
		}
		a, err = cfg.Provider(ctx, r, nil, emit, opts)
		a.Metrics.FirstPreviewMS = first
	} else {
		a, err = replay(ctx, c, r, cfg.Skills, &item.Trace)
	}
	item.Latency = time.Since(start).Milliseconds()
	item.Metrics = a.Metrics
	item.Classified = true
	item.Interactive = r.Interactive
	item.Missed, item.FalseClaims = completionErrors(c, a)
	switch {
	case cfg.Live && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		item.Failures = []string{"model timeout"}
		return a, nil
	case err != nil:
		item.Failures = []string{"trial interrupted"}
		return a, err
	}
	for _, p := range a.Proposals {
		item.Proposals = append(item.Proposals, p.Tool)
	}
	item.ExtraActions = max(0, len(a.Proposals)-len(c.Want.Proposals))
	item.Interruptions = item.interruptions(c.Mode, a)
	graded := item.Trace
	if cfg.Saved {
		graded.Rejected = nil // A comparison counts corrected calls on their own.
	}
	if c.Robin != nil {
		actions = robinActions(asked)
	}
	item.Failures = c.mistakes(part{ID: c.ID, Reply: a.Final, Proposals: a.Proposals, Actions: actions, Calls: c.Replay.Calls, Trace: graded, Metrics: a.Metrics}, a, graded, cfg.Live)
	if n := c.Want.Interruptions; n != nil && *n != item.Interruptions {
		item.Failures = append(item.Failures, "interruption count")
	}
	if cfg.Live && a.Metrics.Tokens <= 0 {
		item.Failures = append(item.Failures, "missing token usage")
	}
	if cfg.Seen != nil {
		cfg.Seen(c, a, item.Trace, actions)
	}
	return a, nil
}
