package chat

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type ScenarioEdit struct {
	expectedNet string
	ID          string              `json:"id,omitempty"`
	Rev         int64               `json:"rev,omitzero"`
	Plan        agenttools.Scenario `json:"plan"`
}

type ProjectScenario struct {
	Quote   *PriceQuote         `json:"quote,omitempty"`
	ID      string              `json:"id"`
	Message string              `json:"messageId,omitempty"`
	Topic   string              `json:"topicId"`
	Rev     int64               `json:"rev"`
	Plan    agenttools.Scenario `json:"plan"`
	Changed bool                `json:"changed"`
	Impact  Impact              `json:"impact"`
}

type LineChange struct {
	Title    string `json:"title"`
	Currency string `json:"currency"`
	Delta    string `json:"delta"`
}

type Impact struct {
	Lines         []LineChange    `json:"lines,omitempty"`
	BreakEven     string          `json:"breakEven,omitempty"`
	WorthChecking bool            `json:"worthChecking,omitzero"`
	Direction     string          `json:"direction"`
	Currencies    []BalanceChange `json:"currencies,omitempty"`
	StartDays     int             `json:"startDays,omitzero"`
	EndDays       int             `json:"endDays,omitzero"`
	Warnings      []string        `json:"warnings,omitempty"`
	Blocked       bool            `json:"blocked,omitzero"`
}

type BalanceChange struct {
	Currency  string `json:"currency"`
	Before    string `json:"before"`
	After     string `json:"after"`
	Delta     string `json:"delta"`
	Remaining string `json:"remaining,omitempty"`
}

const scenarioFields = `jsonb_build_object('id',a.id,'messageId',a.message_id,'topicId',a.topic_id,'rev',a.rev,'plan',a.plan,
 'quote',(SELECT jsonb_build_object('scheduleId',q.schedule_id,'status',q.status,'rate',q.rate,
 'source',q.source,'summary',q.summary,'checked',q.checked) FROM scenario_prices q WHERE q.scenario_id=a.id AND q.scenario_rev=a.rev),
 'changed',a.budget_rev<>(t.cost_plan->>'rev')::bigint OR a.limits_rev<>t.limits_rev)`
const visibleScenarios = `(SELECT jsonb_agg(` + scenarioFields + ` ORDER BY a.changed_at DESC,a.id)
 FROM project_scenarios a JOIN topics t ON t.id=a.topic_id)`

func (b Budget) line(name string) int {
	return slices.IndexFunc(b.Items, func(i Expense) bool { return strings.EqualFold(i.Title, name) })
}

func (e Expense) fixed() bool { return e.Stage == "actual" || e.Stage == "committed" }

// projectCosts never mutates the input. A hypothetical change cannot
// remove money already spent or turn an obligation back into an estimate.
func projectCosts(b Budget, a agenttools.Scenario) (Budget, string) {
	b.Items = slices.Clone(b.Items)
	b.Totals = nil
	for _, title := range a.Drops {
		i := b.line(title)
		if i < 0 {
			return b, "A cost to remove is no longer in this project."
		}
		if b.Items[i].fixed() {
			return b, "Paid and committed costs must stay in the plan."
		}
		b.Items = slices.Delete(b.Items, i, i+1)
	}
	for _, c := range a.Costs {
		i := b.line(c.Title)
		if i < 0 {
			b.Items = append(b.Items, Expense{Cost: c})
			continue
		}
		if b.Items[i].fixed() {
			return b, "Paid and committed costs must stay in the plan."
		}
		b.Items[i].Cost = c
	}
	return b, ""
}

// Itemized changes explain why an apparent saving can reverse. A line
// moved to a new currency contributes a subtraction and an addition.
func changedLines(old, next Budget) []LineChange {
	type unit struct{ currency, name string }
	amounts := map[unit]*big.Int{}
	titles := map[unit]string{}
	for pass, b := range []Budget{old, next} {
		for _, line := range b.Items {
			key := unit{line.Currency, strings.ToLower(line.Title)}
			titles[key] = line.Title
			x := line.value(b.People)
			if pass == 0 {
				x.Neg(x)
			}
			if amounts[key] == nil {
				amounts[key] = x
			} else {
				amounts[key].Add(amounts[key], x)
			}
		}
	}
	var result []LineChange
	for k, v := range amounts {
		if v.Sign() != 0 {
			result = append(result, LineChange{titles[k], k.currency, money(v)})
		}
	}
	slices.SortFunc(result, func(a, b LineChange) int { return strings.Compare(a.Currency+a.Title, b.Currency+b.Title) })
	return result
}

func compareCosts(current, alternative Budget, limits *ProjectLimits) Impact {
	result := Impact{Direction: "same", Lines: changedLines(current, alternative)}
	before, after := current.amounts(), alternative.amounts()
	if limits != nil && limits.Budget != "" && (limits.Basis == "person" || limits.Basis == "total") && after[limits.Currency] == nil {
		after[limits.Currency] = &amounts{}
	}
	for currency := range before {
		if after[currency] == nil {
			after[currency] = &amounts{}
		}
	}
	var less, more bool
	for currency, to := range after {
		from := before[currency]
		if from == nil {
			from = &amounts{}
		}
		diff := new(big.Int).Sub(&to.sum, &from.sum)
		line := BalanceChange{Currency: currency, Before: money(&from.sum), After: money(&to.sum), Delta: money(diff)}
		if limits != nil && currency == limits.Currency && (limits.Basis == "person" || limits.Basis == "total") {
			cap := costValue(agenttools.Cost{Amount: limits.Budget, Quantity: 1, Scope: limits.Basis}, current.People)
			cap.Sub(cap, &to.sum)
			line.Remaining = money(cap)
			if cap.Sign() < 0 {
				result.Warnings = append(result.Warnings, "Over budget by "+currency+" "+money(cap.Abs(cap))+".")
			}
		}
		result.Currencies = append(result.Currencies, line)
		less = less || diff.Sign() < 0
		more = more || diff.Sign() > 0
	}
	slices.SortFunc(result.Currencies, func(a, b BalanceChange) int { return strings.Compare(a.Currency, b.Currency) })
	switch {
	case less && more:
		result.Direction = "mixed"
		result.Warnings = append(result.Warnings, "Costs move in opposite directions across currencies. No exchange rate assumed.")
	case less:
		result.Direction = "less"
	case more:
		result.Direction = "more"
	}
	return result
}

func scenarioImpact(b Budget, a agenttools.Scenario, l *ProjectLimits) Impact {
	next, problem := projectCosts(b, a)
	if problem != "" {
		return Impact{Direction: "review", Warnings: []string{problem}, Blocked: true}
	}
	result := compareCosts(b, next, l)
	if a.Start != "" && b.Start != "" {
		result.StartDays = daysBetween(b.Start, a.Start)
		result.EndDays = daysBetween(b.End, a.End)
		if result.StartDays != 0 || result.EndDays != 0 {
			result.Warnings = append(result.Warnings, "Check timed commitments before moving these dates.")
		}
	} else if a.Start != "" && l != nil && l.Start != "" {
		result.StartDays = daysBetween(l.Start, a.Start)
		result.EndDays = daysBetween(l.End, a.End)
		if result.StartDays < 0 || result.EndDays > 0 {
			result.Warnings = append(result.Warnings, "This changes the project’s date range. Check timed commitments before switching.")
		}
	}
	if l != nil && l.Required != "" {
		result.Warnings = append(result.Warnings, "Check the project’s must-have requirements.")
	}
	return result
}

func (w *Workspace) comparePlans() {
	for i, a := range w.Scenarios {
		for _, t := range w.Topics {
			if t.ID == a.Topic && t.Budget != nil {
				w.Scenarios[i].Impact = a.assess(*t.Budget, t.Limits)
				break
			}
		}
	}
}

func (c WorkChange) changeScenario(ctx context.Context, tx pgx.Tx) error {
	if !c.projectEdit() {
		return ErrWorkInvalid
	}
	if c.Action == "delete_scenario" {
		if err := cancelChecks(ctx, tx, "", c.Target); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM project_scenarios a USING topics t
 WHERE a.id=$1 AND a.rev=$2 AND a.topic_id=t.id AND t.in_workspace AND t.state='active'`, c.Target, c.Rev)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	if c.Scenario == nil || !c.Scenario.Plan.Valid() {
		return ErrWorkInvalid
	}
	edit := *c.Scenario
	b, err := loadBudget(ctx, tx, c.Target)
	if err != nil {
		return err
	}
	if b.Rev != c.Rev {
		return ErrWorkChanged
	}
	if edit.expectedNet != "" {
		items := make([]agenttools.Cost, 0, len(b.Items))
		for _, line := range b.Items {
			items = append(items, line.Cost)
		}
		if net, ok := edit.Plan.NetChange(items, b.People); !ok || net != edit.expectedNet {
			return ErrWorkChanged
		}
	}
	if _, problem := projectCosts(b, withRate(edit.Plan, "0")); problem != "" {
		return ErrWorkInvalid
	}
	if edit.ID == "" {
		if edit.Rev != 0 {
			return ErrWorkInvalid
		}
		_, err = tx.Exec(ctx, `INSERT INTO project_scenarios(id,topic_id,plan,budget_rev,limits_rev)
 SELECT $1,id,$3,$4,limits_rev FROM topics WHERE id=$2`, c.CommandID, c.Target, edit.Plan, b.Rev)
		return err
	}
	if !ValidID(edit.ID) || edit.Rev <= 0 {
		return ErrWorkInvalid
	}
	if err := clearDecision(ctx, tx, c.Target, edit.ID); err != nil {
		return err
	}
	if err := cancelChecks(ctx, tx, "", edit.ID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE project_scenarios a SET plan=$3,budget_rev=$4,limits_rev=t.limits_rev,
 rev=a.rev+1,changed_at=clock_timestamp() FROM topics t WHERE a.id=$1 AND a.topic_id=t.id AND t.id=$2 AND a.rev=$5`,
		edit.ID, c.Target, edit.Plan, b.Rev, edit.Rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// An owner can request a comparison in Main Chat or in a project.
// The model cannot adopt one. Main Chat gets only a link.
func (j *Job) planScenarios(ctx context.Context, tx pgx.Tx, mid, linked string) error {
	for _, p := range j.proposals {
		if p.Tool != "compare_plan" {
			continue
		}
		if !j.interactive || j.task != "" || j.scheduled || j.event || j.callback != "" || currentOnly(j.owner) || p.Alternative == nil {
			return ErrWorkInvalid
		}
		if p.Alternative.Missing != nil && j.noResearch {
			return ErrWorkInvalid
		}
		topic, expected, err := j.costProject(p.Target, linked)
		if err != nil {
			return err
		}
		edit := ScenarioEdit{Plan: *p.Alternative, expectedNet: p.NetChange}
		for _, a := range j.scenarios {
			if strings.EqualFold(a.Plan.Title, edit.Plan.Title) {
				edit.ID, edit.Rev = a.ID, a.Rev
			}
		}
		c := WorkChange{CommandID: newID(), Action: "save_scenario", Target: topic, Rev: expected, Scenario: &edit}
		if err := c.changeScenario(ctx, tx); err != nil {
			return err
		}
		id := edit.ID
		if id == "" {
			id = c.CommandID
		}
		if err := bindDecision(ctx, tx, topic, id, p.TaskID, j.taskTargets[p.TaskID]); err != nil {
			return err
		}
		if j.main {
			if err := linkTopic(ctx, tx, mid, topic); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(ctx, "UPDATE project_scenarios SET message_id=$2 WHERE id=$1", id, mid); err != nil {
			return err
		}
	}
	return nil
}

func readPlans(ctx context.Context, tx pgx.Tx, topic string, b Budget, l *ProjectLimits) ([]ProjectScenario, error) {
	var out []ProjectScenario
	err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+scenarioFields+` ORDER BY a.changed_at DESC,a.id)
 FROM (SELECT * FROM project_scenarios WHERE topic_id=$1 ORDER BY changed_at DESC,id LIMIT 6) a JOIN topics t ON a.topic_id=t.id`, topic).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Impact = out[i].assess(b, l)
	}
	return out, nil
}
