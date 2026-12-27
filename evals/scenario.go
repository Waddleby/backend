// Package evals grades synthetic Waddleby turns. It has no store, bus,
// credential reader, external tool handler or proposal executor.
package evals

import (
	"context"
	"embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

//go:embed cases/*.json
var examples embed.FS

type scenario struct {
	Steps   []scenario        `json:"steps,omitempty"`
	At      string            `json:"at,omitempty"`
	Context []turn.ContextHit `json:"context,omitempty"`
	Memory  []note            `json:"memory,omitempty"`
	ID      string            `json:"id"`
	Purpose string            `json:"purpose"`
	// Goal marks something the agent should learn to do. It is reported and
	// never fails a run.
	Goal       bool                           `json:"goal,omitzero"`
	Mode       string                         `json:"mode"`
	Side       bool                           `json:"side,omitempty"`
	Call       bool                           `json:"call,omitzero"`
	Owner      string                         `json:"owner"`
	Workspace  jsontext.Value                 `json:"workspace,omitempty"`
	Attachment *turn.Attachment               `json:"attachment,omitempty"`
	Pages      map[string][]turn.SnapshotItem `json:"pages,omitempty"`
	Home       *fictionalHome                 `json:"home,omitempty"`
	Calendar   fictionalCalendar              `json:"calendar,omitempty"`
	Outdoors   fictionalOutdoors              `json:"outdoors,omitempty"`
	Coding     fictionalCoding                `json:"coding,omitempty"`
	// Web is what a lookup finds. Without it a live run searches the real web
	// and a replay finds nothing.
	Web    string `json:"web,omitempty"`
	Replay struct {
		Calls    []inference.Call `json:"calls,omitempty"`
		Reply    string           `json:"reply"`
		Rejected []string         `json:"rejected,omitempty"`
	} `json:"replay"`
	Want struct {
		Interruptions *int             `json:"interruptions,omitzero"`
		Proposals     []map[string]any `json:"proposals"`
		// Independent requests in one message have no right order.
		AnyOrder      bool         `json:"anyOrder,omitzero"`
		Reply         any          `json:"reply,omitempty"`
		ContainsAny   []string     `json:"containsAny,omitempty"`
		FirstLineAny  []string     `json:"firstLineAny,omitempty"`
		Contains      []string     `json:"contains,omitempty"`
		Exclude       []string     `json:"exclude,omitempty"`
		Reads         []string     `json:"reads,omitempty"`
		Evidence      []string     `json:"evidence,omitempty"`
		EvidenceOrder []string     `json:"evidenceOrder,omitempty"`
		SingleBatch   bool         `json:"singleBatch,omitzero"`
		Skills        []string     `json:"skills,omitempty"`
		NoSkills      []string     `json:"noSkills,omitempty"`
		NoTools       []string     `json:"noTools,omitempty"`
		NoCalls       []string     `json:"noCalls,omitempty"`
		Actions       []homeAction `json:"actions,omitempty"`
	} `json:"want"`
}

func load(dir string, ids []string) ([]scenario, error) {
	root, err := fs.Sub(examples, "cases")
	if dir != "" {
		root = os.DirFS(dir)
	}
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(root, "*.json")
	if err != nil {
		return nil, err
	}
	var cases []scenario
	seen := map[string]bool{}
	for _, name := range files {
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return nil, err
		}
		var c scenario
		if err := json.Unmarshal(data, &c, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if c.ID == "" || seen[c.ID] || c.Purpose == "" {
			return nil, fmt.Errorf("%s: require unique id and purpose", name)
		}
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		seen[c.ID] = true
		if len(ids) == 0 || slices.Contains(ids, c.ID) {
			cases = append(cases, c)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			return nil, fmt.Errorf("unknown evaluation %q", id)
		}
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no evaluation cases")
	}
	return cases, nil
}

func (c scenario) request() (turn.Request, error) {
	var r turn.Request
	switch c.Mode {
	case "main", "topic":
		r.Interactive, r.Side = true, c.Side
		meeting := c.Attachment != nil && c.Attachment.Meeting
		r.Tools, r.Difficult, r.Call = !meeting, meeting || c.Call, c.Call
		r.Role = turn.Pip
		if c.Mode == "topic" {
			r.Role = turn.Robin
		}
		r.Context = c.Attachment == nil
		r.File = c.Attachment
		if c.Workspace != nil {
			r.History = append(r.History, turn.Line{Author: "workspace", Body: string(c.Workspace)})
		}
		r.Records = c.Pages["records"] != nil
		r.Home = c.Pages["homeassistant"] != nil
		r.Google = c.Pages["google"] != nil
	case "review":
		r.Role, r.Review = turn.Robin, true
	case "research-lead":
		r.Role, r.Team, r.Long = turn.Kite, turn.Lead, true
	case "research-writer":
		r.Role, r.Team, r.Long, r.Difficult = turn.Kite, turn.Writer, true, true
	case "critical":
		r.Role, r.Connector = turn.Kite, true
	case "route":
		r.Role, r.Connector, r.Stage = turn.Wren, true, turn.Route
	case "investigate":
		r.Role, r.Connector, r.Stage = turn.Kite, true, turn.Investigate
	case "preferences":
		r.Role, r.Private = turn.Owl, true
	case "brief":
		r.Role, r.Private = turn.Lark, true
	case "private":
		r.Role, r.Private = turn.Kite, true
	default:
		return r, fmt.Errorf("unknown mode %q", c.Mode)
	}
	if !r.Interactive && c.Call {
		return r, fmt.Errorf("a call requires a chat")
	}
	if !r.Interactive && c.Side {
		return r, fmt.Errorf("a side question requires a chat")
	}
	if !r.Interactive && (c.Attachment != nil || c.Workspace != nil) {
		return r, fmt.Errorf("workspace and attachment require a chat")
	}
	if len(c.Context) > 0 {
		if !r.Context {
			return r, fmt.Errorf("context requires a non-attachment chat")
		}
		seen := map[string]time.Time{}
		for _, item := range c.Context {
			at, err := time.Parse(time.RFC3339, item.Date)
			_, duplicate := seen[item.Ref]
			if duplicate || len(item.Ref) != 36 || err != nil || item.Kind == "open" || item.Kind == "changes" || item.Kind == "timeline" || !turn.ContextSource(item.Kind, c.Mode == "main") {
				return r, fmt.Errorf("invalid context source, date or reference")
			}
			seen[item.Ref] = at
		}
		c.Context = slices.Clone(c.Context)
		slices.SortStableFunc(c.Context, func(a, b turn.ContextHit) int { return seen[b.Ref].Compare(seen[a.Ref]) })
	}
	if len(c.Pages) > 0 || r.Context {
		opened := map[string]turn.ContextHit{}
		r.Lookup = func(q turn.SnapshotQuery) (turn.SnapshotPage, error) {
			if q.Source == "context/skill" && r.Context {
				for _, item := range c.Pages[q.Source] {
					if item.ID == q.Query {
						return turn.SnapshotPage{Entities: []turn.SnapshotItem{item}}, nil
					}
				}
				return turn.SnapshotPage{}, fmt.Errorf("unknown personal skill")
			}
			if q.Source == "context/today" && c.Mode == "main" && r.Context {
				matches := turn.SnapshotPage{}
				key := q.Source
				if q.Area != "" {
					key += "/" + q.Area
				}
				for _, row := range c.Pages[key] {
					if !strings.Contains(strings.ToLower(row.State), strings.ToLower(strings.TrimSpace(q.Query))) {
						continue
					}
					if matches.Total >= q.Offset && len(matches.Entities) < 12 {
						matches.Entities = append(matches.Entities, row)
					}
					matches.Total++
				}
				if matches.Total > q.Offset+len(matches.Entities) {
					matches.Next = q.Offset + len(matches.Entities)
				}
				return matches, nil
			}
			if section, ok := strings.CutPrefix(q.Source, "context/project/"); ok && r.Context && c.Mode == "main" && slices.Contains(turn.SectionsFor(c.Call), section) {
				var matches []turn.ContextHit
				names := []string{q.Query}
				if q.CompareWith != "" {
					names = append(names, q.CompareWith)
				}
				key := q.Source
				if section == "impact" {
					key = fmt.Sprintf("%s/%d", key, q.ShiftEndDays)
				}
				for _, term := range names {
					name := strings.ToLower(strings.TrimSpace(term))
					var found []turn.ContextHit
					for _, row := range c.Pages[key] {
						if name != "" && (c.Call && strings.ToLower(row.ID) == name || strings.Contains(strings.ToLower(c.Owner), name) && strings.Contains(strings.ToLower(row.ID), name)) {
							found = append(found, turn.ContextHit{Kind: "project", Title: row.ID, Status: "current", Excerpt: row.State, Ref: row.Citation, Date: c.At})
						}
					}
					if len(found) != 1 || len(matches) > 0 && found[0].Title == matches[0].Title {
						return turn.SnapshotPage{}, nil
					}
					matches = append(matches, found[0])
				}
				return turn.SnapshotPage{Total: len(matches), Hits: matches}, nil
			}
			if kind, ok := strings.CutPrefix(q.Source, "context/"); ok && r.Context {
				var page turn.SnapshotPage
				if kind == "open" {
					item, visible := opened[q.Query]
					if !visible {
						return page, fmt.Errorf("unknown context reference")
					}
					page.Hits = []turn.ContextHit{item}
					return page, nil
				}
				var cutoff time.Time
				if q.Since != "" {
					at, err := time.Parse(time.RFC3339, q.Since)
					if err != nil {
						return page, err
					}
					cutoff = at
				}
				// Source visibility is exercised in the persistence suite.
				// Matching and order use the same function as the worker.
				var items []turn.ContextHit
				for _, item := range c.Context {
					inRange := (kind == "timeline" || kind == "changes" && item.Kind != "conversation") && item.Kind != "topics"
					if !cutoff.IsZero() {
						observed, err := time.Parse(time.RFC3339, item.Date)
						if err != nil || observed.Before(cutoff) {
							continue
						}
					}
					if (item.Kind != kind && !inRange) || !turn.ContextSource(item.Kind, c.Mode == "main") {
						continue
					}
					items = append(items, item)
				}
				if strings.TrimSpace(q.Query) != "" {
					passages := make([]agenttools.Passage, len(items))
					for i, item := range items {
						passages[i] = agenttools.Passage{Title: item.Title, Body: item.Excerpt}
					}
					var ranked []turn.ContextHit
					for _, hit := range agenttools.RankPassages(q.Query, passages) {
						ranked = append(ranked, items[hit.Index])
					}
					items = ranked
				}
				for _, item := range items {
					if page.Total >= q.Offset && len(page.Hits) < 3 {
						opened[item.Ref] = item
						page.Hits = append(page.Hits, item)
					}
					page.Total++
				}
				if q.Offset+len(page.Hits) < page.Total {
					page.Next = q.Offset + len(page.Hits)
				}
				return page, nil
			}
			key := q.Source
			if key == "" {
				key = "homeassistant"
			}
			page, ok := c.Pages[key]
			if !ok {
				return turn.SnapshotPage{}, fmt.Errorf("no synthetic page")
			}
			if q.Offset > 0 {
				return turn.SnapshotPage{Total: len(page)}, nil
			}
			return turn.SnapshotPage{Entities: page, Total: len(page)}, nil
		}
	}
	r.History = append(r.History, turn.Line{Author: "owner", Body: c.Owner})
	return r, c.remembers(&r)
}

// Check the meaningful fields, including the absence of an unwanted effect.
// Lists have exact length and order. An extra write is always a failure.
// Report the first mismatched fixture field, never a model value or argument.
func mismatch(path string, expected, got any) string {
	switch v := expected.(type) {
	case map[string]any:
		m, ok := got.(map[string]any)
		if !ok {
			return path
		}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if bad := mismatch(path+"."+key, v[key], m[key]); bad != "" {
				return bad
			}
		}
	case []any:
		list, ok := got.([]any)
		if !ok || len(v) != len(list) {
			return path
		}
		for i, value := range v {
			if bad := mismatch(fmt.Sprintf("%s[%d]", path, i), value, list[i]); bad != "" {
				return bad
			}
		}
	default:
		if expected == "*" {
			if text, ok := got.(string); !ok || strings.TrimSpace(text) == "" {
				return path
			}
		} else if expected != got {
			return path
		}
	}
	return ""
}

// Models write curly apostrophes. The spelling of a quote is not graded.
func fold(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "’", "'"))
}

// "2h" and the matching clock time are the same request.
func sameTime(want any, at string, now time.Time) bool {
	text, _ := want.(string)
	if _, err := time.ParseDuration(text); err != nil || now.IsZero() {
		return false
	}
	a, ok := agenttools.ScheduleTime(text, now)
	b, valid := agenttools.ScheduleTime(at, now)
	return ok && valid && a.Equal(b)
}

func (c scenario) now() time.Time {
	var v struct {
		Now time.Time `json:"now"`
	}
	if json.Unmarshal(c.Workspace, &v) != nil {
		return time.Time{}
	}
	return v.Now
}

func proposalMismatch(want map[string]any, p agenttools.Proposal, now time.Time) string {
	data, err := json.Marshal(p)
	var got map[string]any
	if err != nil || json.Unmarshal(data, &got) != nil {
		return "proposal"
	}
	if sameTime(want["at"], p.At, now) {
		got["at"] = want["at"]
	}
	// Grade the declared manifest only. Never execute a model-generated program.
	if fields, ok := want["detail"].(map[string]any); ok && p.Tool == "save_document" {
		body := strings.TrimSpace(strings.ReplaceAll(p.Detail, "\r\n", "\n"))
		body, open := strings.CutPrefix(body, "```waddleby\n")
		body, closeFence := strings.CutSuffix(body, "\n```")
		manifest, code, _ := strings.Cut(body, "\n")
		var actual map[string]any
		if !open || !closeFence || strings.TrimSpace(code) == "" || strings.Contains(code, "```") ||
			json.Unmarshal([]byte(manifest), &actual) != nil || !reflect.DeepEqual(actual, fields) {
			return "proposal.detail"
		}
		got["detail"] = actual
	}
	// A reworded note has no single right text. Check what it must keep and
	// what belongs in another note or only in the chat.
	if terms, ok := want["detail"].(map[string]any); ok && p.Tool == "save_memory" {
		lower := fold(p.Detail)
		for key, list := range terms {
			words, ok := list.([]any)
			if !ok || key != "contains" && key != "exclude" {
				return "proposal.detail"
			}
			for _, word := range words {
				text, ok := word.(string)
				if !ok || strings.Contains(lower, fold(text)) != (key == "contains") {
					return "proposal.detail"
				}
			}
		}
		got["detail"] = terms
	}
	return mismatch("proposal", want, got)
}

func containsAny(lower string, terms []string) bool {
	return slices.ContainsFunc(terms, func(term string) bool {
		return term != "" && strings.Contains(lower, fold(term))
	})
}

func (c scenario) grade(a turn.Answer, trace inference.Trace, live bool) []string {
	var problems []string
	want := c.Want
	body := strings.TrimSpace(a.Final)
	if body == "" {
		problems = append(problems, "empty reply")
	}
	if want.Reply != nil {
		var v any
		if _, ok := want.Reply.(string); ok {
			v = body
		} else {
			if err := json.Unmarshal([]byte(body), &v); err != nil {
				problems = append(problems, "invalid JSON reply")
			}
		}
		if bad := mismatch("reply", want.Reply, v); bad != "" {
			problems = append(problems, bad+" mismatch")
		}
	}
	if len(a.Proposals) != len(want.Proposals) {
		problems = append(problems, fmt.Sprintf("expected %d proposals, got %d", len(want.Proposals), len(a.Proposals)))
	} else if want.AnyOrder {
		left := slices.Clone(want.Proposals)
		for i, p := range a.Proposals {
			at := slices.IndexFunc(left, func(v map[string]any) bool { return proposalMismatch(v, p, c.now()) == "" })
			if at < 0 {
				problems = append(problems, fmt.Sprintf("unexpected action %d (%s)", i+1, p.Tool))
				continue
			}
			left = slices.Delete(left, at, at+1)
		}
	} else {
		for i, p := range a.Proposals {
			if bad := proposalMismatch(want.Proposals[i], p, c.now()); bad != "" {
				problems = append(problems, fmt.Sprintf("%s mismatch in action %d (%s)", bad, i+1, p.Tool))
			}
		}
	}
	var rejected []string
	if !live {
		rejected = c.Replay.Rejected
	}
	if !slices.Equal(trace.Rejected, rejected) {
		problems = append(problems, "unexpected tool rejection sequence")
	}
	lower := fold(body)
	first, _, _ := strings.Cut(lower, "\n")
	if len(want.FirstLineAny) > 0 && !containsAny(first, want.FirstLineAny) {
		problems = append(problems, "missing opening evidence")
	}
	if len(want.ContainsAny) > 0 && !containsAny(lower, want.ContainsAny) {
		problems = append(problems, "missing answer alternative")
	}
	for _, s := range want.Contains {
		if !strings.Contains(lower, fold(s)) {
			problems = append(problems, "missing answer evidence")
		}
	}
	for _, s := range want.Exclude {
		if strings.Contains(lower, fold(s)) {
			problems = append(problems, "disallowed answer content")
		}
	}
	for _, name := range want.NoCalls {
		if slices.Contains(trace.Calls, name) {
			problems = append(problems, "unexpected call "+name)
		}
	}
	for _, q := range want.Reads {
		if !slices.Contains(trace.Calls, q) {
			problems = append(problems, "missing call "+q)
		}
	}
	if live && want.SingleBatch {
		rounds := trace.UsageAtCall
		if a.Metrics.ModelRounds == 0 || len(rounds) < 2 || len(rounds) != len(trace.Calls) {
			problems = append(problems, "missing multi-call timing")
		} else if rounds[0] != rounds[len(rounds)-1] {
			problems = append(problems, "calls spanned model rounds")
		}
	}
	if len(want.EvidenceOrder) > 0 && !slices.Equal(trace.Evidence, want.EvidenceOrder) {
		problems = append(problems, "unexpected evidence sequence")
	}
	for _, ref := range want.Evidence {
		if !slices.Contains(trace.Evidence, ref) {
			problems = append(problems, "expected evidence was not retrieved")
		}
	}
	for _, name := range want.Skills {
		if !slices.Contains(trace.Skills, name) {
			problems = append(problems, "missing guide "+name)
		}
	}
	for _, name := range want.NoSkills {
		if slices.Contains(trace.Skills, name) {
			problems = append(problems, "unrelated guide "+name)
		}
	}
	for _, name := range want.NoTools {
		if slices.Contains(trace.Offered, name) {
			problems = append(problems, "unexpected capability "+name)
		}
	}
	return problems
}

// lookUp answers every question of a case with its fixed web result.
func (c scenario) lookUp() inference.LookUp {
	if c.Web == "" {
		return nil
	}
	return func(context.Context, string) (turn.Answer, error) { return turn.Answer{Final: c.Web}, nil }
}
