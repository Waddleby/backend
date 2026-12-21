package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Dates and prices establish whether an interaction is possible. Only the
// reviewer judges whether it matters (e.g. a remote event versus a trip).
type projectDate struct {
	Previous    string `json:"previous"`
	PreviousEnd string `json:"previous_end"`
	Topic       string `json:"topic"`
	Title       string `json:"title"`
	ID          string `json:"id"`
	Label       string `json:"label"`
	Start       string `json:"start"`
	End         string `json:"finish"`
	Was         string `json:"was"`
}

const dateRows = `(SELECT jsonb_agg(to_jsonb(d)||jsonb_build_object(
 'previous',lower(t.previous_window),'previous_end',upper(t.previous_window)-1) ORDER BY d.topic,d.id)
 FROM project_dates d LEFT JOIN topics t ON t.id=d.id AND t.previous_window IS NOT NULL
 AND t.window_seq>coalesce((SELECT max(context_floor) FROM chat_memory m JOIN topics v ON v.id=m.chat_id
 WHERE v.is_chat OR v.id=d.topic),0))`

func (d projectDate) name() string {
	if d.ID == d.Topic {
		return d.Title
	}
	return d.Title + " · " + d.Label
}

// Generate each overlap once. A change of ordering belongs to the project
// that moved. Compare dates as stated on the source, never as UTC instants.
func (w *Workspace) dependencies(t WorkTopic, now time.Time) []ReviewItem {
	var out []ReviewItem
	today := now.Format(time.DateOnly)
	add := func(other, id, text string) {
		out = append(out, ReviewItem{Kind: "dependency", Related: other, ID: signature(t.ID, other, id, text)[:20], Text: text})
	}
	for _, a := range w.dates {
		if a.Topic != t.ID || a.End < today || !agenttools.CleanDate(a.Start) || !agenttools.CleanDate(a.End) {
			continue
		}
		for _, b := range w.dates {
			if a.ID == b.ID || b.End < today || !agenttools.CleanDate(b.Start) || !agenttools.CleanDate(b.End) {
				continue
			}
			if a.Topic == b.Topic && (a.ID == a.Topic || b.ID == b.Topic) {
				continue
			}
			id := a.ID + "/" + b.ID
			switch {
			case a.Was != "" && a.Was <= b.Start && a.Start > b.Start:
				add(b.Topic, id, fmt.Sprintf("%s moved from %s to %s. %s starts on %s. Check whether it can still go ahead.", a.name(), a.Was, a.Start, b.name(), b.Start))
			case a.Was >= b.Start && a.Start < b.Start:
				add(b.Topic, id, fmt.Sprintf("%s moved from %s to %s, ahead of %s on %s. Check the gap between the two.", a.name(), a.Was, a.Start, b.name(), b.Start))
			case w.Initiative == "Proactive" && a.Topic != b.Topic && a.ID == a.Topic && b.ID == b.Topic &&
				a.End < b.Start && daysBetween(a.End, b.Start) <= 3:
				// Only the earlier project considers a tight handoff. The
				// reviewer decides whether travel or preparation is relevant.
				add(b.Topic, id, fmt.Sprintf("%s ends %s and %s starts %s (%s). Check travel and preparation time before relying on the gap.", a.Title, a.End, b.Title, b.Start, windowRelation(a.Start, a.End, b.Start, b.End)))
			case a.Topic < b.Topic && a.Start <= b.End && b.Start <= a.End && (a.Was == "" || a.Was == a.Start) && (b.Was == "" || b.Was == b.Start):
				start, end := max(a.Start, b.Start), min(a.End, b.End)
				when := start
				if start != end {
					when += " – " + end
				}
				add(b.Topic, id, fmt.Sprintf("%s and %s overlap on %s. Check whether both plans can work.", a.name(), b.name(), when))
			}
		}
	}
	// A moved date creates an opening only when it actually conflicted
	// before. The reviewer decides if the events concern the same person.
	for _, s := range w.Scenarios {
		p, x := s.Plan, s.Impact
		if s.Topic != t.ID || s.Changed || p.Start < today || !agenttools.CleanDate(p.Start) || !agenttools.CleanDate(p.End) ||
			x.Blocked || x.Direction != "less" || len(x.Currencies) != 1 || p.Missing != nil && (s.Quote == nil || s.Quote.Status != "verified" || s.Quote.Source == "") {
			continue
		}
		cost := x.Currencies[0]
		if !strings.HasPrefix(cost.Delta, "-") {
			continue
		}
		var freed *projectDate
		blocked := false
		for i, d := range w.dates {
			if d.Topic == t.ID && d.ID == t.ID {
				continue
			}
			if d.Start <= p.End && d.End >= p.Start {
				blocked = true
				break
			}
			if d.Topic == t.ID {
				continue
			}
			was, end := d.Previous, d.PreviousEnd
			if was == "" {
				was, end = d.Was, d.Was
			}
			if was != "" && was <= p.End && end >= p.Start {
				freed = &w.dates[i]
			}
		}
		if blocked || freed == nil {
			continue
		}
		for _, c := range w.Commitments {
			day := c.Due.In(now.Location()).Format(time.DateOnly)
			if (c.State == "waiting" || c.State == "due") && day >= p.Start && day <= p.End {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		add(freed.Topic, s.ID+"/"+freed.ID, fmt.Sprintf("%s now starts %s, clear of %s (%s – %s). Estimated saving %s %s on recorded costs. Recheck availability and any missing costs before switching.", freed.name(), freed.Start, p.Title, p.Start, p.End, cost.Currency, strings.TrimPrefix(cost.Delta, "-")))
	}
	// A departure date alone doesn't prove an overnight stay is needed.
	// Keep this as a question and quote only the actual per-night rate.
	for _, flight := range w.Shortlists {
		if flight.Topic != t.ID || flight.Category != "flight" || flight.Changed {
			continue
		}
		f := currentPick(flight)
		if f == nil || f.Report.Start < today || !agenttools.CleanDate(f.Report.Start) {
			continue
		}
		for _, stay := range w.Shortlists {
			if stay.Topic != t.ID || stay.Category != "stay" || stay.Changed {
				continue
			}
			h := currentPick(stay)
			if h == nil || !agenttools.CleanDate(h.Report.Start) || daysBetween(f.Report.Start, h.Report.Start) != 1 {
				continue
			}
			text := fmt.Sprintf("%s departs %s. Check-in at %s starts %s. Check whether you need an extra night.", f.Report.Name, f.Report.Start, h.Report.Name, h.Report.Start)
			if _, ok := agenttools.Measured(h.Report.Price); ok && stay.Basis == "night" && h.Report.Currency != "" {
				text += " Listed rate " + h.Report.Currency + " " + h.Report.Price + " per night."
			}
			add(t.ID, f.ID+"/"+h.ID, text)
		}
	}
	slices.SortFunc(out, func(a, b ReviewItem) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func currentPick(b Shortlist) *Choice {
	for i := range b.Options {
		c := &b.Options[i]
		if c.State == "selected" && c.Current && c.Report.Availability != "unavailable" {
			return c
		}
	}
	return nil
}

func (w *Workspace) reviewFacts(t WorkTopic, now time.Time) ([]ReviewItem, []ReviewItem) {
	if t.ManagedPaused {
		return nil, nil
	}
	local := w.findings(t, now)
	candidates := w.dependencies(t, now)
	all := slices.Concat(candidates, local)
	eligible := all
	if w.Initiative == "Balanced" {
		eligible = candidates
	}
	// A non-price constraint can still make a more expensive option worth
	// investigating. Offer only an existing, unasked public quote request.
	if w.Initiative == "Proactive" && (t.Goal != "" || t.ManagedGoal != "") {
		for _, a := range w.Scenarios {
			if a.Topic != t.ID || a.Changed || a.Quote != nil || a.Plan.Missing == nil || a.Impact.Blocked || a.Impact.WorthChecking {
				continue
			}
			item := ReviewItem{Kind: "investigate", ID: a.ID, version: a.Rev, Text: a.Plan.Title + " · unknown cost: " + a.Plan.Missing.Title}
			all = append(all, item)
			eligible = all
		}
	}
	facts := w.planFacts(t)
	if t.ManagedGoal != "" {
		facts = append(facts, w.projectSignals(t, now, len(facts) > 0)...)
		t.Goal = ""
	}
	all = append(all, facts...)
	eligible = append(eligible, facts...)
	return all, assessmentItems(t, eligible)
}

// In a mixed review the only allowed model output is a selection. The
// message itself is reconstructed from the revalidated, pinned facts.
func reviewSelection(body string, facts []ReviewItem) (string, *ReviewItem) {
	if !slices.ContainsFunc(facts, ReviewItem.needsSelection) {
		// Never publish a rejected structured response as prose.
		if strings.HasPrefix(strings.TrimSpace(body), "{") {
			return "NO_UPDATE", nil
		}
		return body, nil
	}
	var choice struct {
		Focus string `json:"focus"`
	}
	if json.Unmarshal([]byte(body), &choice, json.RejectUnknownMembers(true)) == nil && choice.Focus != "" {
		for _, f := range facts {
			if f.ID == choice.Focus && !f.privateInput() {
				text := f.Text
				if f.Due != nil {
					text += " · " + f.Due.Format(time.RFC3339)
				}
				return text, &f
			}
		}
	}
	return "NO_UPDATE", nil
}

// An end-date simulation is a read. Never apply a scenario, infer a price
// per day, or borrow a booking title, traveler identity or task description.
func projectImpact(ctx context.Context, tx pgx.Tx, id string, shift int) (string, error) {
	l, _, err := loadLimits(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if l.Start == "" || l.End == "" {
		return "Missing planned dates. No change made.", nil
	}
	end, err := time.Parse(time.DateOnly, l.End)
	if err != nil {
		return "", err
	}
	proposed := end.AddDate(0, 0, shift).Format(time.DateOnly)
	if proposed < l.Start || !agenttools.CleanDate(proposed) {
		return "Invalid proposed window. No change made.", nil
	}
	b, err := loadBudget(ctx, tx, id)
	if err != nil {
		return "", err
	}
	b.summarize(&l)
	parts := []string{fmt.Sprintf("Simulation only. Start %s. End %s → %s. Extra costs unpriced.", l.Start, l.End, proposed)}
	for _, total := range b.Totals {
		if total.Remaining != "" {
			parts = append(parts, fmt.Sprintf("Current headroom %s %s before extra costs or reserves.", total.Currency, total.Remaining))
		}
	}
	rows, err := tx.Query(ctx, `WITH downstream AS (
 SELECT t.topic_id,count(DISTINCT t.id) AS waiting FROM task_plans p JOIN chat_tasks t ON p.task_id=t.id
 JOIN plan_items i ON i.id=ANY(p.requires) AND i.topic_id=$1 AND i.state<>'done'
 WHERE t.codex_visible AND t.state='open' GROUP BY t.topic_id
 )
 SELECT t.name,coalesce(t.project_limits->>'start',''),coalesce(t.project_limits->>'end',''),coalesce(d.waiting,0)
 FROM topics t LEFT JOIN downstream d ON t.id=d.topic_id
 WHERE t.id<>$1 AND t.state='active' AND t.in_workspace AND t.codex_visible AND NOT t.is_chat
 AND (d.waiting>0 OR (t.project_limits->>'end'>=$2 AND t.project_limits->>'start'<=$3))
 ORDER BY d.waiting DESC NULLS LAST,t.project_limits->>'start',t.id LIMIT 9`, id, l.Start, end.AddDate(0, 0, max(0, shift)+7).Format(time.DateOnly))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for i := 0; rows.Next(); i++ {
		if i == 8 {
			parts = append(parts, "More plans omitted.")
			break
		}
		var title, start, finish string
		var waiting int
		if err := rows.Scan(&title, &start, &finish, &waiting); err != nil {
			return "", err
		}
		line := title
		if start != "" && finish != "" {
			line += fmt.Sprintf(" (%s – %s): %s → %s", start, finish, windowRelation(l.Start, l.End, start, finish), windowRelation(l.Start, proposed, start, finish))
		}
		if waiting > 0 {
			line += fmt.Sprintf(" · %d open tasks depend on this project", waiting)
		}
		parts = append(parts, line)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	parts = append(parts, "Coverage: active project windows through seven days after the later end and open dependent tasks only.")
	return strings.Join(parts, "\n"), nil
}

func windowRelation(start, end, otherStart, otherEnd string) string {
	first, last := max(start, otherStart), min(end, otherEnd)
	if last < first {
		gap := daysBetween(last, first) - 1
		if gap == 1 {
			return "1 full day between"
		}
		return fmt.Sprintf("%d full days between", gap)
	}
	return fmt.Sprintf("overlap %s – %s", first, last)
}
