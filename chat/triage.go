package chat

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/triage"
	"waddleby.local/waddleby/turn"
)

type TriageConfig struct {
	Timing        string
	SelfHosted    bool
	Mode          string
	Confidence    float64
	Window        time.Duration
	MonthlyTokens int
	Decide        triage.Decide
}

// ConfigureTriage runs once before starting connector subscriptions.
func (s *Store) ConfigureTriage(c TriageConfig) error {
	if c.Mode != "local" && c.Mode != "shadow" && c.Mode != "filter" || c.Window < time.Second || c.Window > time.Hour || c.MonthlyTokens < 0 || c.MonthlyTokens > 1_000_000_000 || c.Mode != "local" && c.Decide == nil {
		return errors.New("invalid triage mode, window or input token budget")
	}
	if c.Confidence == 0 {
		c.Confidence = triage.DefaultConfidence
	}
	if !(c.Confidence > 0 && c.Confidence <= 1) {
		return errors.New("triage confidence must be above 0 and at most 1")
	}
	switch c.Timing {
	case "":
		c.Timing = "observe"
	case "off", "observe", "adaptive":
	default:
		return errors.New("invalid update timing policy")
	}
	s.triage = c
	return nil
}

// Triage never holds a conversation slot or database transaction across a
// network call. The normal worker can accept a critical event throughout.
func (s *Store) Triage(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if err := s.screen(ctx, time.Now()); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("screen", err)
		}
	}
	return nil
}

const pendingTriage = ` FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 WHERE e.state='queued' AND NOT e.critical AND e.triage='pending' AND ` + keptEvent

// entryDevice finds doors, windows, locks, alarms and hazard sensors. The scorer
// may not drop one, and must not see it next to a mail that could ask for that.
// A sensor without a class may be a door. In shadow mode the scorer drops
// nothing and still sees everything, so that its trial stays comparable.
const entryDevice = `(e.connector ~ '^homeassistant(_|$)' AND (e.resource_id ~ '^(alarm_control_panel|alert|cover|lock|siren|valve)\.'
 OR e.resource_id LIKE 'binary_sensor.%' AND coalesce((SELECT r->>'deviceClass' FROM jsonb_array_elements(a.resources) r WHERE r->>'id'=e.resource_id LIMIT 1),'')
  IN ('','door','garage_door','window','opening','lock','smoke','gas','carbon_monoxide','moisture','heat','safety','tamper','problem')))`

func (s *Store) screen(ctx context.Context, now time.Time) error {
	cfg := s.triage
	if !s.schedule.connectorChecks {
		return nil
	}
	var due bool
	err := s.db.QueryRow(ctx, `SELECT NOT (SELECT paused FROM chat_automation) AND (
 EXISTS(SELECT FROM connector_events WHERE state='queued' AND triage='checking' AND triage_at<now()-interval '30 seconds') OR
 (SELECT min(received_at)<=$1 OR count(*)>=$2 FROM (SELECT received_at`+pendingTriage+` ORDER BY received_at LIMIT $2) q) IS TRUE)`, now.Add(-cfg.Window), triage.BatchLimit).Scan(&due)
	if err != nil || !due {
		return err
	}

	local := now.In(s.schedule.zone)
	input := triage.Batch{Time: local.Format(time.RFC3339), Quiet: s.schedule.quiet(now)}
	var ids []string
	var sampled []bool
	var reserved int
	var checking bool
	var disposition string
	var reviewRequired, ownerMatch bool
	err = s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		var paused bool
		if err := tx.QueryRow(ctx, "SELECT paused FROM chat_automation").Scan(&paused); err != nil || paused {
			return false, err
		}
		// An interrupted request may have spent its allowance. Never resubmit it.
		tag, err := tx.Exec(ctx, `UPDATE connector_events SET triage='fallback' WHERE state='queued' AND triage='checking' AND triage_at<now()-interval '30 seconds'`)
		if err != nil {
			return false, err
		}
		rows, err := tx.Query(ctx, `SELECT e.id::text,e.connector,e.resource_id,e.body,e.prior_state,p.choice,e.sample IS NOT NULL,a.owner_context,e.audience,`+matchingRule+`,$2 AND `+entryDevice+`,
 (EXISTS(SELECT FROM adaptations h WHERE h.kind='priority' AND h.positive AND (h.connector='' OR h.connector=e.connector AND h.principal=e.account) AND h.subject=lower(e.mail_sender)) OR e.priority OR e.watch_id IS NOT NULL OR e.resource_id='' OR e.conflicting_evidence OR p.choice<>'' OR `+matchingRule+`<>'' OR `+linkedEvent+` OR `+recentMiss+` OR `+watchedEntity+` OR EXISTS(SELECT FROM chat_commitments c WHERE `+matchingCommitment+`))
  FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account JOIN wake_preferences p ON p.id=e.id
  WHERE e.state='queued' AND NOT e.critical AND e.triage='pending' AND `+keptEvent+`
  ORDER BY e.received_at,e.id LIMIT $1`, triage.BatchLimit, cfg.Mode == "filter")
		if err != nil {
			return false, err
		}
		defer rows.Close()
		size := 0
		var overheard, entries []string
		for rows.Next() {
			var id, audience string
			var hasSample, entry, guarded bool
			var owner connector.AccountContext
			var item triage.Item
			if err := rows.Scan(&id, &item.Source, &item.Resource, &item.Text, &item.Previous, &item.Preference, &hasSample, &owner, &audience, &item.Rule, &entry, &guarded); err != nil {
				return false, err
			}
			if entry {
				entries = append(entries, id)
				continue
			}
			people, projects := owner.Matches(item.Resource, item.Text)
			// Slack would not notify the owner about a conversation between
			// others. Keep it only if they asked to hear about it.
			if audience == connector.AudienceOthers && !guarded && len(people)+len(projects) == 0 {
				overheard = append(overheard, id)
				continue
			}
			ownerMatch = ownerMatch || len(people)+len(projects) > 0
			guarded = guarded || ownerMatch
			size += len(item.Text) + len(item.Previous)
			if size > 24<<10 {
				break
			}
			ids = append(ids, id)
			input.Items = append(input.Items, item)
			sampled = append(sampled, hasSample)
			reviewRequired = reviewRequired || guarded
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		if err := dismissOverheard(ctx, tx, overheard); err != nil {
			return false, err
		}
		if len(entries) > 0 {
			if _, err := tx.Exec(ctx, "UPDATE connector_events SET triage='local',triage_at=now() WHERE id=ANY($1::uuid[])", entries); err != nil {
				return false, err
			}
		}
		if len(ids) == 0 {
			return tag.RowsAffected() > 0 || len(overheard)+len(entries) > 0, nil
		}
		// Evaluate a batch once under the clock. A handled item has either
		// been classified locally or released straight to Wren.
		group := newID()
		if _, err := tx.Exec(ctx, "UPDATE connector_events SET trial=$1 WHERE id=ANY($2::uuid[])", group, ids); err != nil {
			return false, err
		}
		kept := 0
		for i, id := range ids {
			if sampled[i] {
				handled, err := s.considerPattern(ctx, tx, id)
				if err != nil {
					return false, err
				}
				if handled {
					continue
				}
			}
			ids[kept], input.Items[kept] = id, input.Items[i]
			kept++
		}
		if kept == 0 {
			return true, nil
		}
		ids = ids[:kept]
		input.Items = input.Items[:kept]
		route := "local"
		// Do not split a mixed group or pay for a second classifier when an
		// owner's instruction, commitment or explicit watch needs review.
		skipClassifier := reviewRequired || len(ids) == 1
		if cfg.Mode != "local" && !ownerMatch && !skipClassifier {
			err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT left(name,100) FROM topics WHERE in_workspace AND state='active' ORDER BY pinned DESC,last_activity_at DESC LIMIT 12)`).Scan(&input.Topics)
			if err != nil {
				return false, err
			}
			route = "checking"
			if !cfg.SelfHosted {
				month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, local.Location())
				var used int64
				if err := tx.QueryRow(ctx, "SELECT coalesce(sum(triage_tokens),0) FROM connector_events WHERE triage_tokens>0 AND triage_at>=$1", month).Scan(&used); err != nil {
					return false, err
				}
				cost, err := triage.Reserve(input)
				switch {
				case err != nil:
					route = "fallback"
				case int64(cost)+used > int64(cfg.MonthlyTokens):
					route = "budget"
				default:
					reserved = cost
				}
			}
			checking = route == "checking"
		}
		disposition = route
		_, err = tx.Exec(ctx, `UPDATE connector_events SET triage=$2,triage_at=now(),triage_tokens=CASE WHEN id=$3 THEN $4::int ELSE 0 END WHERE id=ANY($1::uuid[])`, ids, route, ids[0], reserved)
		return true, err
	})
	if err == nil && disposition != "" {
		s.Metrics.Count("screen", disposition)
	}
	if err != nil || !checking {
		return err
	}

	attempt := attemptID()
	_, err = s.db.Exec(ctx, `INSERT INTO inference_attempts(id,job_id,kind,lease_at,inputs)
	SELECT $1,$2,'triage',now(),jsonb_build_object('count',$3::int,'reserved',$4::int,'mode',$5::text)`, attempt, ids[0], len(ids), reserved, cfg.Mode)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, triage.Timeout+2*time.Second)
	result, callErr := cfg.Decide(call, input)
	if callErr != nil && ctx.Err() == nil {
		s.Metrics.Warn("triage_rpc", callErr)
	} else if callErr == nil {
		s.Metrics.Count("triage_rpc", "ok")
	}
	cancel()
	outcome := "returned"
	if callErr != nil {
		outcome = "unknown"
	}
	var used turn.Metrics
	if result.Tokens > 0 && result.Tokens <= 1_000_000 {
		used.Tokens = int64(result.Tokens)
		// An older triage service only reports the total.
		if input := result.Tokens - result.Output; result.Model != "" && len(result.Model) <= 128 && result.Output >= 0 && result.Cached >= 0 && result.Cached <= input {
			used.Model, used.Input, used.Cached, used.Output = result.Model, int64(input), int64(result.Cached), int64(result.Output)
		}
	}
	if _, err = s.db.Exec(ctx, `UPDATE inference_attempts SET outcome=$2, finished_at=now(), disposition=CASE WHEN $2='returned' THEN 'committed' ELSE 'uncertain' END,
	metrics=$3 WHERE id=$1`, attempt, outcome, used); err != nil {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		if callErr == nil && result.Tokens >= 0 && result.Tokens <= 1_000_000 {
			// Without reported usage a metered request keeps its reservation.
			result.Tokens = cmp.Or(result.Tokens, reserved)
			if _, err := tx.Exec(ctx, `UPDATE connector_events SET triage_tokens=$2 WHERE id=$1`, ids[0], result.Tokens); err != nil {
				return false, err
			}
		} else {
			result.Answers = nil
		}
		for i, id := range ids {
			answer := result.Answers[triage.Name(i)]
			route := cfg.Mode
			switch answer.Choice {
			case "ignore", "remember", "digest", "wake", "urgent":
			default:
				answer = triage.Answer{}
				route = "fallback"
			}
			vote := answer.Choice
			sure := answer.Sure(cfg.Confidence)
			// Only opt-in filtering can drop noise. Recheck explicit preferences
			// and pending commitments under the clock, including changes made
			// during the Decisions call. Mark an unsure vote too, so the lab can
			// show what a lower confidence limit would have dropped.
			item := input.Items[i]
			if (route == "filter" || route == "shadow") && item.Preference == "" && item.Rule == "" && (vote == "ignore" || vote == "digest" || vote == "remember" && item.Resource != "") {
				tag, err := tx.Exec(ctx, `UPDATE connector_events e SET triage_eligible=true,shadow_skip=$2 FROM wake_preferences p,connector_accounts a
 WHERE e.id=$1 AND p.id=e.id AND a.id=e.connector AND a.account=e.account AND e.state='queued'
 AND e.triage='checking' AND NOT EXISTS(SELECT FROM adaptations h WHERE h.kind='priority' AND h.positive AND (h.connector='' OR h.connector=e.connector AND h.principal=e.account) AND h.subject=lower(e.mail_sender)) AND NOT e.priority AND NOT e.critical AND e.watch_id IS NULL AND p.choice='' AND `+matchingRule+`=''
 AND NOT EXISTS (SELECT FROM chat_commitments c WHERE `+matchingCommitment+`) AND NOT `+linkedEvent+` AND NOT `+recentMiss+` AND NOT `+watchedEntity+`
 AND NOT (SELECT paused FROM chat_automation)`, id, sure)
				if err != nil {
					return false, err
				}
				if route == "filter" && sure && tag.RowsAffected() == 1 {
					handled, err := s.applyVote(ctx, tx, id, item, answer, now)
					if err != nil {
						return false, err
					}
					if handled {
						continue
					}
				}
			}
			_, err := tx.Exec(ctx, `UPDATE connector_events SET triage=$2,triage_vote=$3,triage_confidence=$4 WHERE id=$1 AND triage='checking'`, id, route, vote, answer.Confidence)
			if err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// dismissOverheard settles events before any model sees them, like other noise.
func dismissOverheard(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE connector_events SET triage='local',state='silent',reason='triage_noise',body='',finished_at=now(),counted=false,
 topic_id=(SELECT id FROM topics WHERE is_chat) WHERE id=ANY($1::uuid[]) AND state='queued'`, ids); err != nil {
		return err
	}
	for _, id := range ids {
		if err := recordNotice(ctx, tx, id, "event", "silent", "triage_noise", nil); err != nil {
			return err
		}
	}
	return nil
}

// Only an existing observation can supply brief text or short-lived context.
// A scorer can never set the recipient, edit a fact or write owner memory.
func (s *Store) applyVote(ctx context.Context, tx pgx.Tx, id string, item triage.Item, answer triage.Answer, now time.Time) (bool, error) {
	vote := answer.Choice
	state, reason := "silent", "triage_noise"
	switch vote {
	case "ignore":
	case "remember":
		if item.Resource == "" {
			return false, nil
		}
		reason = "triage_context"
	case "digest":
		state, reason = "deferred", "triage_digest"
	default:
		return false, nil
	}
	var topic, label string
	err := tx.QueryRow(ctx, `UPDATE connector_events e SET triage='filter',triage_vote=$2,triage_confidence=$5,state=$3,reason=$4,
 body=CASE WHEN $2='remember' THEN left(e.body,512) ELSE '' END,finished_at=now(),counted=false,topic_id=(SELECT id FROM topics WHERE is_chat)
 WHERE e.id=$1 AND e.state='queued' AND e.triage='checking' AND e.shadow_skip
 RETURNING e.topic_id::text,coalesce((SELECT display_label FROM connector_accounts a WHERE a.id=e.connector AND a.account=e.account),'')`, id, vote, state, reason, answer.Confidence).Scan(&topic, &label)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = recordNotice(ctx, tx, id, "event", state, reason, nil); err != nil {
		return false, err
	}
	if vote == "digest" {
		summary := []rune(strings.Join(strings.Fields(readableEvent(item.Text)), " "))
		if len(summary) > 320 {
			summary = append(summary[:319], '…')
		}
		morning := s.schedule.nextMorning(now)
		err = holdForBrief(ctx, tx, id, "event", topic, fromSource(item.Source, label, string(summary)), &morning)
	}
	return true, err
}
