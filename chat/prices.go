package chat

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type PriceQuote struct {
	Schedule string     `json:"scheduleId"`
	Status   string     `json:"status"`
	Rate     string     `json:"rate,omitempty"`
	Source   string     `json:"source,omitempty"`
	Summary  string     `json:"summary,omitempty"`
	Checked  *time.Time `json:"checked,omitempty"`
}

func withRate(a agenttools.Scenario, rate string) agenttools.Scenario {
	if a.Missing != nil {
		a.Costs = append(slices.Clone(a.Costs), a.Missing.Cost(rate))
		a.Missing = nil
	}
	return a
}

func (a ProjectScenario) resolved() (agenttools.Scenario, bool) {
	if a.Plan.Missing == nil {
		return a.Plan, true
	}
	if a.Quote == nil || a.Quote.Status != "verified" || a.Changed || a.Quote.Rate == "" {
		return a.Plan, false
	}
	return withRate(a.Plan, a.Quote.Rate), true
}

// A missing positive charge matters if it can erase a saving or push
// the project over its ceiling. Never present the lower bound as a total.
func (a ProjectScenario) assess(b Budget, l *ProjectLimits) Impact {
	if plan, ok := a.resolved(); ok {
		return scenarioImpact(b, plan, l)
	}
	need := a.Plan.Missing
	base := withRate(a.Plan, "0")
	x := scenarioImpact(b, base, l)
	if x.Blocked {
		return x
	}
	next, _ := projectCosts(b, base)
	before, after := b.amounts()[need.Currency], next.amounts()[need.Currency]
	if before == nil {
		before = &amounts{}
	}
	if after == nil {
		after = &amounts{}
	}
	difference := new(big.Int).Sub(&before.sum, &after.sum)
	if difference.Sign() > 0 {
		x.BreakEven = money(difference)
		x.WorthChecking = true
	}
	if l != nil && l.Budget != "" && l.Currency == need.Currency && (l.Basis == "person" || l.Basis == "total") {
		cap := costValue(agenttools.Cost{Amount: l.Budget, Scope: l.Basis, Quantity: 1}, b.People)
		x.WorthChecking = x.WorthChecking || after.sum.Cmp(cap) <= 0
	}
	x.Direction = "unknown"
	x.Warnings = append(x.Warnings, "The alternative excludes "+need.Title+" until a price is verified.")
	return x
}

// End any outstanding check in the same transaction as the change to
// its inputs. This also withdraws results being held for the morning.
func cancelChecks(ctx context.Context, tx pgx.Tx, topic, id string) error {
	rows, err := tx.Query(ctx, `SELECT q.schedule_id::text FROM scenario_checks q
 JOIN project_scenarios a ON a.id=q.scenario_id AND a.rev=q.scenario_rev
 JOIN chat_schedules s ON s.id=q.schedule_id WHERE NOT s.cancelled AND NOT s.superseded
 AND (a.topic_id=nullif($1,'')::uuid OR a.id=nullif($2,'')::uuid)
 AND (s.due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs r
 WHERE r.schedule_id=s.id AND r.outcome IN ('running','deferred')))`, topic, id)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := retireResearch(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

const pendingPrices = ` FROM project_scenarios a JOIN topics t ON t.id=a.topic_id
 WHERE t.state='active' AND t.codex_visible AND t.in_workspace AND a.plan ? 'missing'
 AND a.budget_rev=(t.cost_plan->>'rev')::bigint AND a.limits_rev=t.limits_rev
 AND NOT EXISTS(SELECT FROM scenario_checks q WHERE q.scenario_id=a.id AND q.scenario_rev=a.rev)
 AND NOT EXISTS(SELECT FROM chat_schedules s WHERE s.topic_id=t.id AND s.kind='research'
  AND (s.due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.outcome='running')))
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)`

func (s *Store) advancePriceChecks(ctx context.Context, now time.Time) error {
	if s.schedule.scheduleLimit == 0 {
		return nil
	}
	var ready bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT "+pendingPrices+")").Scan(&ready); err != nil || !ready {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		return s.queuePrice(ctx, tx, now, "", 0)
	})
}

// An explicit owner request may also price a line with no break-even
// point. Both paths share the topic lease and scheduled AI allowance.
func (s *Store) queuePrice(ctx context.Context, tx pgx.Tx, now time.Time, id string, rev int64) (bool, error) {
	if s.schedule.scheduleLimit == 0 {
		return false, nil
	}
	var room bool
	if err := tx.QueryRow(ctx, "SELECT count(*)<24"+activeSchedules).Scan(&room); err != nil || !room {
		return false, err
	}
	rows, err := tx.Query(ctx, "SELECT "+scenarioFields+",t.cost_plan,t.project_limits"+pendingPrices+`
 AND ($1='' OR a.id=nullif($1,'')::uuid AND a.rev=$2) ORDER BY a.changed_at,a.id`, id, rev)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var a ProjectScenario
		var b Budget
		var l ProjectLimits
		if err := rows.Scan(&a, &b, &l); err != nil {
			return false, err
		}
		if a.Plan.Missing == nil || !a.Plan.Valid() {
			continue
		}
		x := a.assess(b, &l)
		if x.Blocked || id == "" && !x.WorthChecking {
			continue
		}
		rows.Close()
		schedule := newID()
		_, err = tx.Exec(ctx, `WITH booked AS (
   INSERT INTO chat_schedules(id,topic_id,kind,detail,cadence,zone,anchor,due_at)
   VALUES($1,$2,'research',$3,'once',$4,$5,$5) RETURNING id
  ) INSERT INTO scenario_checks(scenario_id,scenario_rev,schedule_id) SELECT $6,$7,id FROM booked`,
			schedule, a.Topic, a.Plan.Missing.Brief, s.schedule.zone.String(), now.Add(15*time.Second), a.ID, a.Rev)
		return err == nil, err
	}
	return false, rows.Err()
}

func (j *Job) priceHistory(ctx context.Context, tx pgx.Tx, zone *time.Location) error {
	var need agenttools.QuoteRequest
	err := tx.QueryRow(ctx, `SELECT a.plan->'missing' FROM chat_schedule_runs r JOIN scenario_checks q USING(schedule_id)
 JOIN project_scenarios a ON a.id=q.scenario_id AND a.rev=q.scenario_rev AND a.topic_id=$2
 WHERE r.turn_id=$1 AND r.outcome='running'`, j.id, j.topic).Scan(&need)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !agenttools.PublicBrief(need.Brief) || !need.Cost("0").Valid() {
		return ErrWorkInvalid
	}
	j.priceCheck = &need
	j.history = []line{{Author: "owner", Body: "Date " + j.asOf.In(zone).Format(time.DateOnly) + ". Return one comparable unit price in " + need.Currency + ". Public question: " + need.Brief}}
	return nil
}

func (j *Job) recordQuote(ctx context.Context, tx pgx.Tx, raw string) (string, error) {
	if len(j.proposals) != 0 {
		return "", ErrWorkInvalid
	}
	need := j.priceCheck
	r, valid := (WebMonitor{Unit: need.Currency}).parse(raw)
	if !valid {
		j.reason = "unverified"
		return "NO_UPDATE", nil
	}
	var a ProjectScenario
	var b Budget
	var l ProjectLimits
	err := tx.QueryRow(ctx, `SELECT `+scenarioFields+`,t.cost_plan,t.project_limits
 FROM chat_schedule_runs run JOIN scenario_checks ck ON ck.schedule_id=run.schedule_id
 JOIN project_scenarios a ON a.id=ck.scenario_id AND a.rev=ck.scenario_rev JOIN topics t ON t.id=a.topic_id
 WHERE run.turn_id=$1 AND run.outcome='running' AND t.id=$2 AND t.state='active'
 AND (SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation)`, j.id, j.topic).Scan(&a, &b, &l)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (a.Changed || a.Plan.Missing == nil || *a.Plan.Missing != *need) {
		j.reason = "superseded"
		return "NO_UPDATE", nil
	}
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE scenario_checks SET rate=$3,source=$4,summary=$5,observed_at=clock_timestamp() WHERE scenario_id=$1 AND scenario_rev=$2`, a.ID, a.Rev, r.Value, r.source, r.Summary)
	if err != nil {
		return "", err
	}
	x := scenarioImpact(b, withRate(a.Plan, r.Value), &l)
	var message strings.Builder
	message.WriteString(a.Plan.Title + " · " + need.Title + " costs " + need.Currency + " " + r.Value + " per unit.")
	for _, p := range x.Lines {
		if p.Currency != need.Currency {
			continue
		}
		verb := "adds"
		n := p.Delta
		if strings.HasPrefix(n, "-") {
			verb = "saves"
			n = n[1:]
		}
		message.WriteString(" " + p.Title + " " + verb + " " + p.Currency + " " + n + ".")
	}
	for _, d := range x.Currencies {
		if d.Currency == need.Currency && d.Delta != "0" && x.Direction != "mixed" {
			if d.Delta[0] == '-' {
				message.WriteString(" The new plan costs " + d.Currency + " " + d.Delta[1:] + " less.")
			} else {
				message.WriteString(" The new plan costs " + d.Currency + " " + d.Delta + " more. I’d keep the current plan on price.")
			}
		}
	}
	return message.String() + "\n" + r.source, nil
}
