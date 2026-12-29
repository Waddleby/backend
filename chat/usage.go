package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/turn"
)

// Usage is aggregated on demand. The live workspace never contains this
// history, and the report never reads prompt text or provider credentials.
type AgentUsage struct {
	Model       string   `json:"model"`
	Tier        string   `json:"tier"`
	Effort      string   `json:"effort"`
	Promotional bool     `json:"promotional"`
	Totals      UsageRow `json:"totals"`
}

type Usage struct {
	Agents     []AgentUsage  `json:"agents"`
	Days       int           `json:"days"`
	Zone       string        `json:"zone"`
	Start      string        `json:"start"`
	End        string        `json:"end"`
	Total      UsageRow      `json:"total"`
	Direct     UsageRow      `json:"direct"`
	Daily      []UsageRow    `json:"daily"`
	Roles      []UsageRow    `json:"roles"`
	Models     []UsageRow    `json:"models"`
	Background []UsageRow    `json:"background"`
	Sources    []UsageSource `json:"sources"`
}

type UsageRow struct {
	Name     string `json:"name"`
	Calls    int    `json:"calls"`
	Busy     int    `json:"busy"`
	Reported int    `json:"reported"`
	Detailed int    `json:"detailed"`
	Errors   int    `json:"errors"`
	Pending  int    `json:"pending"`
	Tokens   int64  `json:"tokens"`
	Uncached int64  `json:"uncached"`
	Cached   int64  `json:"cached"`
	Output   int64  `json:"output"`
	Grouped  int    `json:"grouped"`
	First    *int64 `json:"firstMs,omitempty"`
	Median   *int64 `json:"medianMs,omitempty"`
	P95      *int64 `json:"p95Ms,omitempty"`
}

type UsageSource struct {
	Name      string `json:"name"`
	Received  int    `json:"received"`
	Calls     int    `json:"calls"`
	Tokens    int64  `json:"tokens"`
	Critical  int    `json:"critical"`
	Silent    int    `json:"silent"`
	Deferred  int    `json:"deferred"`
	Delivered int    `json:"delivered"`
	Findings  int    `json:"findings"`
	Useful    int    `json:"useful"`
	Dismissed int    `json:"dismissed"`
	Pending   int    `json:"pending"`
	Failed    int    `json:"failed"`
}

// An admission refusal is counted separately. Unknown outcomes may still
// have used tokens. A reported total alone cannot support a price estimate.
// The web lookups of a turn are a call of their own, because their model costs less.
const usageGroups = `WITH runs AS (
 SELECT a.started_at,a.finished_at,a.kind,a.disposition,a.inputs,lookup,
 CASE WHEN lookup THEN 'returned' ELSE a.outcome END AS outcome,
 CASE WHEN lookup THEN a.metrics->'lookUp'||jsonb_build_object('role',a.metrics->'role') ELSE a.metrics END AS metrics,
 CASE WHEN lookup THEN '{}' ELSE coalesce(a.metrics->'lookUp','{}') END AS apart
 FROM inference_attempts a CROSS JOIN (VALUES(false),(true)) part(lookup)
 WHERE a.started_at>=$1 AND a.started_at<$2 AND (NOT lookup OR a.metrics ? 'lookUp')
), attempts AS (
 SELECT outcome,kind,
 CASE WHEN kind='triage' THEN 'screening' ELSE coalesce(nullif(metrics->>'role',''),'unknown') END AS role,
 coalesce(nullif(metrics->>'model',''),'unknown') AS model,
 coalesce(nullif(metrics->>'tier',''),'default') AS tier,
 coalesce(nullif(metrics->>'effort',''),'default') AS effort,
 (metrics->>'tier'='ultrafast' AND started_at<'2027-03-01 00:00 America/Los_Angeles'::timestamptz) IS TRUE AS promotional,
 to_char(started_at AT TIME ZONE $3,'YYYY-MM-DD') AS day,
 coalesce((inputs->>'interactive')::boolean,false) AS direct,
 coalesce((metrics->>'tokens')::bigint,0)-coalesce((apart->>'tokens')::bigint,0) AS tokens,
 (metrics->>'input')::bigint-coalesce((apart->>'input')::bigint,0) AS input,
 coalesce((metrics->>'cached')::bigint,0)-coalesce((apart->>'cached')::bigint,0) AS cached,
 coalesce((metrics->>'output')::bigint,0)-coalesce((apart->>'output')::bigint,0) AS output,
 (metrics->>'firstPreviewMs')::bigint AS first_ms,
 CASE WHEN NOT lookup THEN greatest(0,round(1000*extract(epoch FROM finished_at-started_at)))::bigint END AS elapsed,
 CASE WHEN disposition='committed' AND outcome='returned' AND kind IN ('route','connector')
 THEN greatest(0,coalesce((inputs->>'observations')::int,0)-1) ELSE 0 END AS grouped
 FROM runs
), rows AS (
 SELECT *,CASE WHEN NOT direct THEN kind END AS background,
 (outcome<>'busy' AND tokens>0 AND input>=cached AND output>=0) AS detail
 FROM attempts
)
SELECT CASE WHEN grouping(tier)=0 THEN 'agent' WHEN grouping(day)=0 THEN 'day' WHEN grouping(role)=0 THEN 'role'
 WHEN grouping(model)=0 THEN 'model' WHEN grouping(background)=0 THEN 'background'
 WHEN grouping(direct)=0 THEN 'direct' ELSE 'total' END AS category,
 coalesce(day,role,model,background,CASE WHEN direct THEN 'direct' WHEN grouping(direct)=0 THEN '' ELSE 'total' END),
 count(*) FILTER(WHERE outcome<>'busy'),count(*) FILTER(WHERE outcome='busy'),
 count(*) FILTER(WHERE tokens>0 AND outcome<>'busy'),count(*) FILTER(WHERE detail),
 count(*) FILTER(WHERE outcome IN ('failed','unknown')),count(*) FILTER(WHERE outcome='pending'),
 coalesce(sum(tokens) FILTER(WHERE outcome<>'busy'),0)::bigint,
 coalesce(sum(input-cached) FILTER(WHERE detail),0)::bigint,
 coalesce(sum(cached) FILTER(WHERE detail),0)::bigint,
 coalesce(sum(output) FILTER(WHERE detail),0)::bigint,
 coalesce(sum(grouped),0)::bigint,
 percentile_disc(0.5) WITHIN GROUP(ORDER BY first_ms) FILTER(WHERE outcome='returned'),
 percentile_disc(0.5) WITHIN GROUP(ORDER BY elapsed) FILTER(WHERE outcome='returned'),
 percentile_disc(0.95) WITHIN GROUP(ORDER BY elapsed) FILTER(WHERE outcome='returned')
 ,coalesce(model,''),coalesce(tier,''),coalesce(effort,''),coalesce(promotional,false)
 FROM rows GROUP BY GROUPING SETS ((),(day),(role),(model),(background),(direct),(role,model,tier,effort,promotional))
 ORDER BY 9 DESC,3 DESC,2`

// A check of several sources counts once for each and shares its tokens by
// events. An investigation is a separate attempt. Triage can combine accounts,
// so its tokens are charged to screening, never to the first connector.
const usageSources = `WITH intake AS (
 SELECT e.connector, count(*) received, count(*) FILTER (WHERE e.critical) critical,
 count(*) FILTER (WHERE e.state='silent') silent, count(*) FILTER (WHERE e.state='deferred') deferred,
 count(*) FILTER (WHERE e.state='delivered') delivered, count(f.event_id) findings,
 count(*) FILTER(WHERE d.rating='helpful') useful,count(*) FILTER(WHERE d.rating='dismissed') dismissed,
 count(*) FILTER(WHERE e.state IN ('running','queued')) pending, count(*) FILTER(WHERE e.state='failed') failed
 FROM connector_events e LEFT JOIN event_findings f ON e.id=f.event_id
 LEFT JOIN delivery_feedback d ON d.event_id=e.id WHERE e.received_at>=$1 AND e.received_at<$2 GROUP BY e.connector
), runs AS (
 SELECT coalesce(m.key,e.connector) connector,count(*) calls,
 coalesce(sum((i.metrics->>'tokens')::bigint*coalesce(m.value::numeric/nullif((i.inputs->>'observations')::int,0),1)),0)::bigint tokens
 FROM inference_attempts i JOIN connector_events e ON e.id=i.job_id
 LEFT JOIN LATERAL jsonb_each_text(i.inputs->'sources') m ON true
 WHERE i.started_at>=$1 AND i.started_at<$2 AND i.outcome<>'busy'
 AND i.kind IN ('connector','critical','route','investigate') GROUP BY 1
)
SELECT connector,coalesce(received,0),coalesce(calls,0),coalesce(tokens,0),coalesce(critical,0),
 coalesce(silent,0),coalesce(deferred,0),coalesce(delivered,0),coalesce(findings,0),coalesce(useful,0),
 coalesce(dismissed,0),coalesce(pending,0),coalesce(failed,0)
 FROM intake FULL JOIN runs USING(connector) ORDER BY 4 DESC,2 DESC,connector`

func (s *Store) Usage(ctx context.Context, days int) (Page, error) {
	if days != 1 && days != 7 && days != 30 {
		return Page{}, ErrWorkInvalid
	}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer rollback(ctx, tx)
	var now time.Time
	var id string
	if err := tx.QueryRow(ctx, "SELECT now(),id::text FROM topics WHERE is_chat").Scan(&now, &id); err != nil {
		return Page{}, err
	}
	zone := s.schedule.zone
	now = now.In(zone)
	start := time.Date(now.Year(), now.Month(), now.Day()+1-days, 0, 0, 0, 0, zone)
	usage := Usage{Days: days, Zone: zone.String(), Start: start.Format(time.DateOnly), End: now.Format(time.DateOnly),
		Agents: []AgentUsage{}, Direct: UsageRow{Name: "direct"}, Roles: []UsageRow{}, Models: []UsageRow{}, Background: []UsageRow{}}
	rows, err := tx.Query(ctx, usageGroups, start, now, usage.Zone)
	if err != nil {
		return Page{}, err
	}
	daily := make(map[string]UsageRow, days)
	var category string
	var agent AgentUsage
	var r UsageRow
	_, err = pgx.ForEachRow(rows, []any{&category, &r.Name, &r.Calls, &r.Busy, &r.Reported, &r.Detailed, &r.Errors, &r.Pending, &r.Tokens,
		&r.Uncached, &r.Cached, &r.Output, &r.Grouped, &r.First, &r.Median, &r.P95, &agent.Model, &agent.Tier, &agent.Effort, &agent.Promotional}, func() error {
		switch category {
		case "total":
			usage.Total = r
		case "direct":
			if r.Name == "direct" {
				usage.Direct = r
			}
		case "day":
			daily[r.Name] = r
		case "agent":
			if r.Calls > 0 {
				r.Name = turn.Role(r.Name).Work()
				agent.Totals = r
				usage.Agents = append(usage.Agents, agent)
			}
		case "role":
			r.Name = turn.Role(r.Name).Work()
			usage.Roles = append(usage.Roles, r)
		case "model":
			usage.Models = append(usage.Models, r)
		case "background":
			if r.Name != "total" {
				usage.Background = append(usage.Background, r)
			}
		}
		return nil
	})
	if err != nil {
		return Page{}, err
	}
	for i := days - 1; i >= 0; i-- {
		key := now.AddDate(0, 0, -i).Format(time.DateOnly)
		row := daily[key]
		row.Name = key
		usage.Daily = append(usage.Daily, row)
	}
	rows, err = tx.Query(ctx, usageSources, start, now)
	if err != nil {
		return Page{}, err
	}
	usage.Sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[UsageSource])
	if err != nil {
		return Page{}, err
	}
	return Page{ChatID: id, Mode: ProtocolMode, Messages: []Message{}, Usage: &usage}, tx.Commit(ctx)
}
