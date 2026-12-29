package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

// A job represents one topic and one evidence snapshot. Only its fingerprint
// goes in the queue. The owner-facing view joins decisions to current rows.
const priorityPrefix = "priorities:"
const rankObjective = "Prioritize the supplied candidates for For You. Use the ranking response format. Decide what would help today, including an unsent next step when useful."

func (p *privateJob) ranking() bool { return strings.HasPrefix(p.key, priorityPrefix) }

type choiceRank struct {
	Source     string `json:"source"`
	Priority   int    `json:"priority"`
	Suggestion string `json:"suggestion,omitempty"`
}
type ranking struct {
	Choices []choiceRank `json:"choices"`
}

func (j *Job) priorityResult(raw string) (string, string, error) {
	var sources []briefSource
	var result ranking
	if json.Unmarshal(j.private.inputs, &sources) != nil || json.Unmarshal([]byte(raw), &result, json.RejectUnknownMembers(true)) != nil || result.Choices == nil || len(result.Choices) > 5 {
		return "", "", ErrWorkInvalid
	}
	seen := map[string]bool{}
	for i, v := range result.Choices {
		if seen[v.Source] || !slices.ContainsFunc(sources, func(x briefSource) bool { return x.ID == v.Source }) || v.Priority < 1 || v.Priority > 5 {
			return "", "", ErrWorkInvalid
		}
		// The ranking still counts without the wording of one step.
		if v.Suggestion = agenttools.OneLine(v.Suggestion); v.Suggestion != "" && !briefText(v.Suggestion, 200) {
			v.Suggestion = ""
			j.lost = append(j.lost, "suggestion")
		}
		result.Choices[i].Suggestion = v.Suggestion
		seen[v.Source] = true
	}
	b, err := json.Marshal(result)
	return "ready", string(b), err
}

type priorityGroup struct {
	topic, key string
	rows       []Opportunity
	evidence   []briefSource
}

func groupsForDay(visible []Opportunity, now time.Time) []priorityGroup {
	var groups []priorityGroup
	for _, v := range visible {
		i := slices.IndexFunc(groups, func(g priorityGroup) bool { return g.topic == v.Topic })
		if i < 0 {
			i = len(groups)
			groups = append(groups, priorityGroup{topic: v.Topic})
		}
		groups[i].rows = append(groups[i].rows, v)
	}
	for i := range groups {
		g := &groups[i]
		// The candidate producer order carries no ranking information.
		slices.SortFunc(g.rows, func(a, b Opportunity) int { return strings.Compare(a.ID, b.ID) })
		parts := []string{g.topic, now.Format(time.DateOnly)}
		for j, v := range g.rows {
			label := shortText(v.Title+" · "+v.Detail+" · "+v.Evidence, 420)
			if v.Kind == "opening" {
				label = v.Title + " · " + v.Detail + " · " + v.Source
			}
			parts = append(parts, v.key, label, fmt.Sprint(v.urgent))
			if v.dismissed > 0 {
				label += fmt.Sprintf(" · %d recent dismissals in this category", v.dismissed)
			}
			g.evidence = append(g.evidence, briefSource{fmt.Sprintf("S%d", j+1), v.Kind, label})
		}
		g.key = priorityPrefix + signature(parts...)
	}
	return groups
}

func (s *Store) queuePriorities(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var room bool
		if err := tx.QueryRow(ctx, `SELECT NOT paused AND initiative<>'Quiet' AND count(job_key)<12 AND coalesce(max(created_at)<now()-interval '10 minutes',true)
 FROM chat_automation LEFT JOIN agent_jobs ON job_key LIKE 'priorities:%' AND created_at>now()-interval '24 hours'
 GROUP BY paused,initiative`).Scan(&room); err != nil || !room {
			return false, err
		}
		visible, _, err := s.candidates(ctx, tx, now)
		if err != nil {
			return false, err
		}
		groups, err := priorityInputs(ctx, tx, visible, now)
		if err != nil {
			return false, err
		}
		for _, g := range groups {
			// One extra admission only after cancellation or a known invalid
			// response. Never rerun a provider call with an uncertain outcome.
			var state string
			var retry bool
			err := tx.QueryRow(ctx, `SELECT state,NOT EXISTS(SELECT FROM inference_attempts WHERE job_id=j.id AND outcome IN ('pending','unknown','failed')) AND NOT EXISTS(SELECT FROM agent_jobs WHERE job_key=$1||':repair')
 FROM agent_jobs j WHERE job_key=$1`, g.key).Scan(&state, &retry)
			if err == nil {
				if !retry || state != "cancelled" && state != "failed" {
					continue
				}
				g.key += ":repair"
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			// No raw reports or tasks are persisted here. Expire at the local day boundary.
			return queuePlanner(ctx, tx, g.topic, "morning", g.key, rankObjective, []briefSource{}, now.Add(15*time.Minute), nextDayStart(now))
		}
		return false, nil
	})
}

func (s *Store) currentPriorities(ctx context.Context, tx pgx.Tx, p *privateJob, topic string) error {
	now := s.schedule.now().In(s.schedule.zone)
	visible, _, err := s.candidates(ctx, tx, now)
	if err != nil {
		return err
	}
	groups, err := priorityInputs(ctx, tx, visible, now)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.topic == topic && g.key == strings.TrimSuffix(p.key, ":repair") {
			p.inputs, err = json.Marshal(g.evidence)
			return err
		}
	}
	return ErrWorkChanged
}

func (g priorityGroup) selectRows(raw string) []Opportunity {
	var r ranking
	if raw == "" || json.Unmarshal([]byte(raw), &r) != nil || r.Choices == nil {
		// Keep current factual offers while the model is busy. Never manufacture
		// a recommendation for an unassessed task.
		rows := slices.DeleteFunc(slices.Clone(g.rows), func(v Opportunity) bool { return v.Kind == "task" && !v.urgent })
		for i := range rows {
			if rows[i].urgent {
				rows[i].importance = 5
			}
		}
		return rows
	}
	var out []Opportunity
	for _, choice := range r.Choices {
		i := slices.IndexFunc(g.evidence, func(x briefSource) bool { return x.ID == choice.Source })
		if i < 0 {
			continue
		}
		v := g.rows[i]
		v.importance = choice.Priority
		if choice.Suggestion != "" {
			if v.Kind == "shortlist" {
				v.Basis = choice.Suggestion
			} else {
				v.Detail = choice.Suggestion + " · " + v.Detail
			}
		}
		out = append(out, v)
	}
	return out
}

func (s *Store) rankedSuggestions(ctx context.Context, tx pgx.Tx, now time.Time) ([]Opportunity, *Opportunity, []string, error) {
	visible, undo, err := s.candidates(ctx, tx, now)
	if err != nil {
		return nil, nil, nil, err
	}
	groups := groupsForDay(visible, now)
	if len(groups) == 0 {
		return nil, undo, nil, nil
	}
	keys := make([]string, 0, len(groups)*2)
	for _, g := range groups {
		keys = append(keys, g.key, g.key+":repair")
	}
	var ready map[string]string
	if err = tx.QueryRow(ctx, `SELECT jsonb_object_agg(split_part(job_key,':repair',1),result) FROM agent_jobs
 WHERE job_key=ANY($1) AND state='ready' AND expires_at>now()`, keys).Scan(&ready); err != nil {
		return nil, nil, nil, err
	}
	var results []Opportunity
	for _, g := range groups {
		results = append(results, g.selectRows(ready[g.key])...)
	}
	slices.SortStableFunc(results, func(a, b Opportunity) int { return b.importance - a.importance })
	var order []string
	for _, v := range results {
		if v.Kind == "task" {
			order = append(order, v.option)
		}
	}
	return results[:min(5, len(results))], undo, order, nil
}
func (s *Store) suggestions(ctx context.Context, tx pgx.Tx, now time.Time) ([]Opportunity, *Opportunity, error) {
	rows, undo, _, err := s.rankedSuggestions(ctx, tx, now)
	return rows, undo, err
}

// A shortlist can offer several verified savings with different practical
// costs. The model selects a source. Go renders all dates, prices and totals.
func tradeoffGroup(drops []Opportunity, limits ProjectLimits) priorityGroup {
	g := priorityGroup{topic: drops[0].Topic, rows: drops}
	parts := []string{g.topic, drops[0].ID, limits.Airlines, limits.Lodging}
	for i, v := range drops {
		label := shortText(v.Title+" · "+v.Detail+" · "+v.Evidence, 480)
		if i == 0 {
			label += " · Airline preference " + limits.Airlines + " · Lodging preference " + limits.Lodging
		}
		parts = append(parts, v.key, label, v.Source)
		g.evidence = append(g.evidence, briefSource{fmt.Sprintf("S%d", i+1), "offer", label})
	}
	g.key = priorityPrefix + "offers:" + signature(parts...)
	return g
}

func priorityInputs(ctx context.Context, tx pgx.Tx, visible []Opportunity, now time.Time) ([]priorityGroup, error) {
	groups := groupsForDay(visible, now)
	var allowed []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT b.id::text FROM shortlists b JOIN opportunity_sources x USING(message_id)
 JOIN chat_entries e ON e.message_id=b.message_id
 WHERE attention_allowed(topic_area(b.topic_id),$1::text::timestamp,false)
 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory c JOIN topics t ON t.id=c.chat_id WHERE t.is_chat OR t.id=b.topic_id),0))`, wall(now)).Scan(&allowed); err != nil {
		return nil, err
	}
	if len(allowed) == 0 {
		return groups, nil
	}
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, g := range w.tradeoffs {
		if slices.Contains(allowed, g.rows[0].ID) {
			g.key += ":" + now.Format(time.DateOnly)
			groups = append(groups, g)
		}
	}
	return groups, nil
}
