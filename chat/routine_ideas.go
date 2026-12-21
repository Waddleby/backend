package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/agenttools"
)

type RoutineExample struct {
	At      time.Time `json:"at"`
	Request string    `json:"request"`
}

type RoutineIdea struct {
	ID       string           `json:"id"`
	Topic    string           `json:"topicId"`
	Rev      int64            `json:"rev"`
	Detail   string           `json:"detail"`
	Cadence  string           `json:"cadence"`
	Examples []RoutineExample `json:"examples"`
}

const ideaRows = `(SELECT jsonb_agg(jsonb_build_object('id',id,'topicId',topic_id,'detail',detail,'cadence',cadence,'rev',rev,
 'examples',(SELECT jsonb_agg(jsonb_build_object('at',date_trunc('second',d.created_at),'request',left(d.body,160)) ORDER BY d.created_at,d.seq)
 FROM dream_material d WHERE d.source=ANY(i.sources))) ORDER BY created_at DESC)
 FROM visible_ideas i)`

// Dreamer identifies equivalent work. Reopen every citation and require
// completed requests from separate occasions in one active conversation.
func offerRoutine(ctx context.Context, tx pgx.Tx, detail, cadence string, sources []string) error {
	detail = strings.TrimSpace(detail)
	if len(sources) < 2 || len(sources) > 8 || len([]rune(detail)) > 240 || detail == "" || strings.ContainsRune(detail, 0) || currentOnly(detail) || (cadence != "daily" && cadence != "weekly") {
		return nil
	}
	// A withdrawn request must not occupy the only review slot forever.
	if _, err := tx.Exec(ctx, `UPDATE routine_ideas SET state='dismissed',rev=rev+1 WHERE state='pending' AND NOT EXISTS(SELECT FROM visible_ideas WHERE id=routine_ideas.id) AND (SELECT learn FROM attention_settings)`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO routine_ideas(topic_id,detail,cadence,sources)
 SELECT t.id,$1,$2,$3 FROM topics t JOIN dream_material d ON t.id=d.topic_id
 WHERE d.source=ANY($3::uuid[]) AND d.speaker='owner' AND t.state='active'
 AND (SELECT learn FROM attention_settings)
 AND NOT EXISTS(SELECT FROM chat_schedules s WHERE s.topic_id=t.id AND s.kind='recurring' AND NOT s.cancelled AND lower(s.detail)=lower($1))
 AND NOT EXISTS(SELECT FROM routine_ideas i WHERE i.topic_id=t.id AND (i.sources && $3 OR lower(i.detail)=lower($1)))
 GROUP BY t.id HAVING count(*)=cardinality($3) AND max(d.created_at)-min(d.created_at)>=interval '12 hours'
 ON CONFLICT DO NOTHING`, detail, cadence, sources)
	return err
}

func (c WorkChange) decideRoutine(ctx context.Context, tx pgx.Tx, policy SchedulePolicy) error {
	if c.fromProposal || c.Target == "" || c.Rev < 1 || c.Title != "" || c.Cooldown != "" || c.Restore != 0 || c.Booking != nil {
		return ErrWorkInvalid
	}
	var topic string
	var rev int64
	err := tx.QueryRow(ctx, `SELECT topic_id::text,work_rev FROM visible_ideas WHERE id=$1 AND rev=$2`, c.Target, c.Rev).Scan(&topic, &rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	state := "dismissed"
	if c.Status == "dismiss" {
		if c.At != "" || c.Answer != "" {
			return ErrWorkInvalid
		}
	} else {
		at, e := time.Parse(time.RFC3339, c.At)
		p := agenttools.Proposal{Tool: "schedule_recurring_task", Detail: strings.TrimSpace(c.Answer), Cadence: c.Status, At: c.At}
		if e != nil || !at.After(time.Now()) || (c.Status != "daily" && c.Status != "weekly") || len([]rune(p.Detail)) > 240 || !p.Valid() {
			return ErrWorkInvalid
		}
		var allowed bool
		if err = tx.QueryRow(ctx, "SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation").Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrWorkBusy
		}
		j := Job{topic: topic, zone: policy.zone.String()}
		if _, err = j.applySchedule(ctx, tx, p, topic, map[string]int64{topic: rev}); err != nil {
			return err
		}
		state = "enabled"
	}
	_, err = tx.Exec(ctx, `UPDATE routine_ideas SET state=$2,rev=rev+1,reviewed_at=now() WHERE id=$1`, c.Target, state)
	return err
}
