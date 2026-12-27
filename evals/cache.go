package evals

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"waddleby.local/waddleby/inference"
	"waddleby.local/waddleby/turn"
)

type cacheTurn struct {
	Request int          `json:"request"`
	Metrics turn.Metrics `json:"metrics"`
}

// CacheRow counts the turns after the first. The first one fills the cache.
type CacheRow struct {
	Workload    string      `json:"workload"`
	Turns       int         `json:"turns"`
	Hits        int         `json:"hits"`
	Prefixes    int         `json:"prefixes"`
	Input       int64       `json:"input"`
	Cached      int64       `json:"cached"`
	FirstInput  int64       `json:"firstInput"`
	FirstCached int64       `json:"firstCached"`
	Details     []cacheTurn `json:"details"`
}

func percent(part, all int64) int64 {
	if all <= 0 {
		return 0
	}
	return (100*part + all/2) / all
}

// Cache measures how much input consecutive synthetic turns reuse. Provider
// must open its own connection every time, as turns minutes apart do. Reusing
// one connection reaches the same cache by itself and hides routing problems.
func (cfg Config) Cache(ctx context.Context, turns int, pause time.Duration, out io.Writer) error {
	if cfg.Provider == nil || turns < 2 || turns > 10 {
		return errors.New("cache measurement needs a provider and 2 to 10 turns")
	}
	rows := []CacheRow{{Workload: "events"}, {Workload: "main chat"}, {Workload: "topic chat"}}
	history := make([][]turn.Line, len(rows))
	for i := range history {
		for n := range 6 {
			history[i] = append(history[i], turn.Line{Author: "owner", Body: fmt.Sprintf("What should we know about day %d in Kyoto?", n+1)},
				turn.Line{Author: "assistant", Body: fmt.Sprintf("Day %d is a calm one. ", n+1) + strings.Repeat("Start early, take the local train and leave the afternoon open for a garden. ", 14)})
		}
	}
	// Without a fresh tag a second run would find its own complete prompts.
	tag := rand.Text()[:8]
	clock := time.Date(2029, 6, 15, 9, 0, 0, 0, time.UTC)
	for n := range turns {
		for i := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			row := &rows[i]
			at := clock.Add(time.Duration(n) * 7 * time.Minute).Format(time.RFC3339)
			var r turn.Request
			if i == 0 {
				r = eventTurn(n, at, tag)
			} else {
				r = chatTurn(row.Workload == "main chat", n, at, tag, history[i])
			}
			var trace inference.Trace
			a, err := cfg.Provider(ctx, r, nil, nil, inference.Options{Profiles: cfg.Profiles, Skills: cfg.Skills, Trace: &trace})
			if err != nil {
				return fmt.Errorf("%s turn %d: %w", row.Workload, n+1, err)
			}
			if i > 0 {
				history[i] = append(history[i], r.History[len(r.History)-1], turn.Line{Author: "assistant", Body: a.Final})
			}
			row.Details = append(row.Details, cacheTurn{n + 1, a.Metrics})
			if n > 0 {
				row.add(a.Metrics)
			}
		}
		if n < turns-1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
		}
	}
	if cfg.JSON {
		if err := json.MarshalWrite(out, rows); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out)
		return err
	}
	if _, err := fmt.Fprintf(out, "%-12s %6s %6s %9s %9s %8s %14s\n", "workload", "turns", "hits", "prefixes", "input", "cached", "between turns"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(out, "%-12s %6d %6d %9d %9d %7d%% %13d%%\n", r.Workload, r.Turns, r.Hits, r.Prefixes, r.Input, percent(r.Cached, r.Input), percent(r.FirstCached, r.FirstInput)); err != nil {
			return err
		}
	}
	return nil
}

func (r *CacheRow) add(m turn.Metrics) {
	r.Turns++
	if m.Cache.Cached > 0 {
		r.Hits++
	}
	r.Input += m.Input
	r.Cached += m.Cached
	r.FirstInput += m.Cache.Input
	r.FirstCached += m.Cache.Cached
	var seen []string
	for _, d := range r.Details {
		if !slices.Contains(seen, d.Metrics.Cache.Prefix) {
			seen = append(seen, d.Metrics.Cache.Prefix)
		}
	}
	r.Prefixes = len(seen)
}

// The sizes follow a week of real use. All content is invented.
func eventTurn(n int, at, tag string) turn.Request {
	body := fmt.Sprintf(`{"localTime":%q,"quietHours":false,"initiative":"Balanced","items":[{"id":"evt1","text":%q,"resource":"sensor.desk_lamp_uptime"}]}`,
		at, fmt.Sprintf("Lamp %s diagnostic uptime counter changed from %d to %d seconds. ", tag, 404+n, 405+n)+strings.Repeat("The reading is within its normal range. ", 18))
	none := func(turn.MemoryQuery) (turn.MemoryPage, error) { return turn.MemoryPage{}, nil }
	return turn.Request{Role: turn.Wren, Connector: true, Stage: turn.Route, History: []turn.Line{{Author: "owner", Body: body}},
		Memory: &turn.MemoryScope{Books: []string{"global"}, Categories: []string{"agenda", "delivery"}}, Recall: none}
}

func chatTurn(main bool, n int, at, tag string, history []turn.Line) turn.Request {
	role, name := turn.Robin, "Kyoto trip"
	if main {
		role, name = turn.Pip, "Main Chat"
	}
	workspace := fmt.Sprintf(`{"attention":{"rev":%d},"currentTopic":%q,"initiative":"Balanced","now":%q,"timezone":"Europe/Zurich","learningEnabled":true,"topics":[{"id":"6f1f6c39-6f63-4f8b-9d1a-0c5b6a0f9a11","title":"Kyoto trip","goal":%q}]}`,
		n, name, at, strings.Repeat("Plan ten calm days in autumn with day trips by train. ", 30))
	lines := append([]turn.Line{{Author: "workspace", Body: workspace}}, history...)
	question := fmt.Sprintf("Without looking anything up or saving anything, name temple idea number %d for Kyoto trip %s and describe it in about four sentences.", n+1, tag)
	none := func(turn.SnapshotQuery) (turn.SnapshotPage, error) { return turn.SnapshotPage{}, nil }
	return turn.Request{Role: role, Interactive: true, Tools: true, Context: true, Lookup: none, History: append(lines, turn.Line{Author: "owner", Body: question})}
}
