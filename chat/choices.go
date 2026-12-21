package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type ProjectChoice struct {
	ID        string `json:"id"`
	Topic     string `json:"topicId"`
	Subject   string `json:"subject"`
	Label     string `json:"label"`
	Revision  int64  `json:"rev"`
	Tasks     int    `json:"tasks"`
	Documents int    `json:"documents"`
	Monitors  int    `json:"monitors"`
	CanUndo   bool   `json:"canUndo"`
}

type boardChange struct {
	ID        string
	Rev       int64
	Selection string
	Changed   string
	State     string
}
type taskChange struct {
	ID     string
	Rev    int64
	Status string
	Review bool
}
type monitorSnapshot struct {
	ID     string
	Rev    int64
	Due    *time.Time
	Reason string
}
type revisionRef struct {
	ID  string
	Rev int64
}
type choiceHistory struct {
	Budget    Budget
	Boards    []boardChange
	Tasks     []taskChange
	Documents []revisionRef
	Monitors  []monitorSnapshot
}

// No undo snapshots leave the database. Recheck the versions under
// the clock on restore, even if the caller just loaded this projection.
const recentChoices = `(SELECT jsonb_agg(jsonb_build_object('id',p.id,'topicId',p.topic_id,'subject',p.subject,'label',p.label,
 'rev',p.plan_rev,'tasks',jsonb_array_length(p.changes->'Tasks'),'documents',jsonb_array_length(p.changes->'Documents'),
 'monitors',jsonb_array_length(p.changes->'Monitors'),'canUndo',t.state='active' AND p.plan_rev=(t.cost_plan->>'rev')::bigint
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(p.changes->'Boards') x WHERE NOT EXISTS(
     SELECT FROM shortlists b WHERE b.id=(x->>'ID')::uuid AND b.rev=(x->>'Rev')::bigint+1))
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(p.changes->'Tasks') x WHERE NOT EXISTS(
     SELECT FROM chat_tasks c WHERE c.id=(x->>'ID')::uuid AND c.rev=(x->>'Rev')::bigint+1))
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(p.changes->'Documents') x WHERE NOT EXISTS(
     SELECT FROM chat_documents c WHERE c.id=(x->>'ID')::uuid AND c.following AND c.rev=(x->>'Rev')::bigint+1))
 AND NOT EXISTS(SELECT FROM jsonb_array_elements(p.changes->'Monitors') x WHERE NOT EXISTS(
     SELECT FROM current_monitors c WHERE c.schedule_id=(x->>'ID')::uuid AND c.status='paused' AND c.ends_at>now() AND c.rev=(x->>'Rev')::bigint+1))
 ) ORDER BY p.decided_at DESC) FROM project_choices p JOIN topics t ON t.id=p.topic_id)`

func choiceCost(list Shortlist, q Choice) (agenttools.Cost, bool) {
	v := q.Report
	c := agenttools.Cost{Title: list.Title, Amount: v.Price, Currency: v.Currency, Scope: "shared", Quantity: 1, Stage: "selected"}
	switch list.Basis {
	case "night":
		c.Quantity = daysBetween(v.Start, v.End)
	case "person":
		c.Scope = "person"
	case "total", "item":
	default:
		return c, false
	}
	return c, c.Valid()
}

// The selected rate is a snapshot. Refreshing public evidence never
// rewrites the owner's budget. Shared nights scale only with duration.
func optionBudget(old Budget, list Shortlist, choice *Choice, boards []Shortlist) (Budget, []string) {
	b := old
	b.Items = slices.Clone(old.Items)
	var notes []string
	i := slices.IndexFunc(b.Items, func(x Expense) bool { return x.Board == list.ID })
	if i >= 0 && b.Items[i].fixed() {
		return b, []string{"The recorded obligation stays in the budget."}
	}
	if choice == nil {
		if i >= 0 {
			b.Items = slices.Delete(b.Items, i, i+1)
		}
		return b, nil
	}
	c, priced := choiceCost(list, *choice)
	if !priced {
		if i >= 0 {
			b.Items = slices.Delete(b.Items, i, i+1)
		}
		return b, []string{"No comparable rate. Add the expense when the price is known."}
	}
	if i < 0 {
		i = b.line(list.Title)
	}
	if i >= 0 && (b.Items[i].fixed() || b.Items[i].Board != "" && b.Items[i].Board != list.ID) {
		return b, []string{"Review the existing expense before changing its rate."}
	}
	if i < 0 {
		b.Items = append(b.Items, Expense{})
		i = len(b.Items) - 1
	}
	b.Items[i] = Expense{ID: b.Items[i].ID, Cost: c, Board: list.ID, Option: choice.ID}
	if list.Category == "flight" && choice.Report.Start != "" && choice.Report.End != "" {
		b.Start, b.End = choice.Report.Start, choice.Report.End
		// Only extend a selected nightly estimate covering exactly the
		// old trip. Other reservations need their own availability check.
		if old.Start != "" && old.End != "" && (old.Start != b.Start || old.End != b.End) {
			for i, line := range b.Items {
				if line.fixed() || line.Board == "" {
					continue
				}
				for _, hotel := range boards {
					if hotel.ID != line.Board || hotel.Topic != list.Topic || hotel.Category != "stay" || hotel.Basis != "night" {
						continue
					}
					for _, room := range hotel.Options {
						if room.ID != line.Option || !room.Current || room.Report.Start != old.Start || room.Report.End != old.End ||
							line.Quantity != daysBetween(old.Start, old.End) {
							continue
						}
						if nights := daysBetween(b.Start, b.End); nights > 0 && nights <= 10000 {
							b.Items[i].Quantity = nights
							b.Items[i].Stage = "estimated"
							notes = append(notes, "Lodging uses the previous nightly rate. Check availability and change fees.")
						}
					}
				}
			}
			if len(notes) == 0 {
				notes = append(notes, "Check lodging and change fees for the new dates.")
			}
		}
	}
	return b, notes
}

func (w *Workspace) optionImpacts() {
	for i, list := range w.Shortlists {
		t := slices.IndexFunc(w.Topics, func(v WorkTopic) bool { return v.ID == list.Topic })
		if t < 0 || w.Topics[t].Budget == nil {
			continue
		}
		b := *w.Topics[t].Budget
		for k, q := range list.Options {
			if !q.Current || q.State != "open" || q.Report.Availability == "unavailable" {
				continue
			}
			next, notes := optionBudget(b, list, &q, w.Shortlists)
			impact := compareCosts(b, next, w.Topics[t].Limits)
			if _, priced := choiceCost(list, q); !priced {
				impact.Direction = "unknown"
				impact.Currencies = nil
			}
			impact.Warnings = append(impact.Warnings, notes...)
			if len(impact.Currencies) > 0 || len(notes) > 0 {
				w.Shortlists[i].Options[k].Impact = &impact
			}
		}
	}
}

func (c WorkChange) applyChoice(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	w, err := readWorkspace(ctx, tx)
	if err != nil {
		return err
	}
	if c.Action == "use_scenario" {
		for _, a := range w.Scenarios {
			if a.ID != c.Target || a.Rev != c.Rev {
				continue
			}
			return c.adopt(ctx, tx, a)
		}
		return ErrWorkChanged
	}
	for _, list := range w.Shortlists {
		var previous string
		for _, e := range list.Options {
			if e.State == "selected" {
				previous = e.ID
			}
		}
		for _, q := range list.Options {
			if q.ID != c.Target {
				continue
			}
			if err := c.choose(ctx, tx); err != nil {
				return err
			}
			if c.Action != "select_option" && q.State != "selected" {
				return nil
			}
			b, err := loadBudget(ctx, tx, list.Topic)
			if err != nil {
				return err
			}
			snapshot := choiceHistory{Budget: b, Boards: []boardChange{{ID: list.ID, Rev: list.Rev, Selection: previous, Changed: q.ID, State: q.State}}}
			var nextChoice *Choice
			label, subject, source := "Cleared "+list.Title, "", ""
			if c.Action == "select_option" {
				nextChoice = &q
				label = list.Title + " · " + q.Report.Name
				subject, source = list.ID, q.Report.Source
				if q.Report.Price != "" {
					label += " · " + q.Report.Currency + " " + q.Report.Price
				}
			}
			next, _ := optionBudget(b, list, nextChoice, w.Shortlists)
			return c.propagate(ctx, tx, list.Topic, snapshot, next, list.Title, label, subject, source)
		}
	}
	return ErrWorkChanged
}

func (c WorkChange) adopt(ctx context.Context, tx pgx.Tx, a ProjectScenario) error {
	plan, ok := a.resolved()
	if !ok || a.Changed || a.Impact.Blocked {
		return ErrWorkChanged
	}
	b, err := loadBudget(ctx, tx, a.Topic)
	if err != nil {
		return err
	}
	next, problem := projectCosts(b, plan)
	if problem != "" {
		return ErrWorkChanged
	}
	if plan.Start != "" {
		next.Start, next.End = plan.Start, plan.End
	}
	snapshot := choiceHistory{Budget: b}
	for i, v := range next.Items {
		if slices.ContainsFunc(plan.Costs, func(cost agenttools.Cost) bool { return strings.EqualFold(cost.Title, v.Title) }) {
			next.Items[i].Board, next.Items[i].Option = "", ""
			next.Items[i].Stage = "selected"
		}
	}
	// Replacing or removing a linked expense releases that pick as well.
	for _, v := range b.Items {
		if v.Board == "" || slices.ContainsFunc(next.Items, func(e Expense) bool { return e.Board == v.Board }) {
			continue
		}
		var rev int64
		err = tx.QueryRow(ctx, `UPDATE shortlists SET rev=rev+1 WHERE id=$1 AND topic_id=$2 RETURNING rev-1`, v.Board, a.Topic).Scan(&rev)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state='open' WHERE list_id=$1 AND state='selected'`, v.Board); err != nil {
			return err
		}
		snapshot.Boards = append(snapshot.Boards, boardChange{ID: v.Board, Rev: rev, Selection: v.Option})
	}
	return c.propagate(ctx, tx, a.Topic, snapshot, next, plan.Title, "Applied "+plan.Title, a.ID, "")
}

func (c WorkChange) propagate(ctx context.Context, tx pgx.Tx, topic string, history choiceHistory, b Budget, title, label, subject, source string) error {
	for i := range b.Items {
		if b.Items[i].ID == "" {
			b.Items[i].ID = newID()
		}
	}
	if b.Start != "" {
		label += " · " + b.Start + " to " + b.End
	}
	if err := saveBudget(ctx, tx, topic, b); err != nil {
		return err
	}
	if err := history.adjustWork(ctx, tx, topic, b, title, label, subject, source); err != nil {
		return err
	}
	if err := history.noteDocuments(ctx, tx, topic, label); err != nil {
		return err
	}
	// pgx's default JSON encoder writes nil slices as null. The revision
	// checks deliberately use arrays even when no linked item changed.
	payload, err := json.Marshal(history)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO project_choices(topic_id,id,subject,label,plan_rev,changes)
 VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(topic_id) DO UPDATE SET id=excluded.id,subject=excluded.subject,label=excluded.label,
 plan_rev=excluded.plan_rev,changes=excluded.changes,decided_at=clock_timestamp()`,
		topic, c.CommandID, c.Target, label, b.Rev+1, payload)
	return err
}

func (c WorkChange) undoChoice(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	var topic string
	var old choiceHistory
	err := tx.QueryRow(ctx, `DELETE FROM project_choices WHERE id=$1 AND plan_rev=$2 RETURNING topic_id::text,changes`, c.Target, c.Rev).Scan(&topic, &old)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	b, err := loadBudget(ctx, tx, topic)
	if err != nil {
		return err
	}
	if b.Rev != c.Rev {
		return ErrWorkChanged
	}
	old.Budget.Rev = b.Rev
	if err = saveBudget(ctx, tx, topic, old.Budget); err != nil {
		return err
	}
	for _, board := range old.Boards {
		tag, err := tx.Exec(ctx, `UPDATE shortlists SET rev=rev+1 WHERE id=$1 AND topic_id=$2 AND rev=$3`, board.ID, topic, board.Rev+1)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state='open' WHERE list_id=$1 AND state='selected'`, board.ID); err != nil {
			return err
		}
		if board.Changed != "" && board.Changed != board.Selection {
			if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state=$2 WHERE id=$1 AND list_id=$3`, board.Changed, board.State, board.ID); err != nil {
				return err
			}
		}
		if board.Selection != "" {
			if _, err = tx.Exec(ctx, `UPDATE shortlist_options SET state='selected' WHERE id=$1 AND list_id=$2`, board.Selection, board.ID); err != nil {
				return err
			}
		}
	}
	return old.restoreWork(ctx, tx, topic)
}
