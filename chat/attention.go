package chat

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

type AreaRule struct {
	Mode   string `json:"mode"`
	Digest string `json:"digest,omitempty"`
}

type Attention struct {
	Learn    bool                `json:"adaptive"`
	Lead     int                 `json:"meetingLead"`
	Learned  []Adaptation        `json:"learned,omitempty"`
	HoursSet bool                `json:"hoursSet"`
	Rev      int64               `json:"rev"`
	Days     []string            `json:"days"`
	Start    string              `json:"start"`
	End      string              `json:"end"`
	Areas    map[string]AreaRule `json:"areas"`
	SignIn   string              `json:"signIn"`
	// Hide, notify or show login codes in mail.
	LoginCodes string `json:"loginCodes"`
	// Whether larger questions get several researchers and a source check.
	ResearchTeam bool `json:"researchTeam"`
	// The hours in force, whether the owner or the server set them.
	QuietStart string `json:"quietStart,omitempty"`
	QuietEnd   string `json:"quietEnd,omitempty"`
}

const attentionJSON = `(SELECT jsonb_build_object('rev',rev,'adaptive',learn,'meetingLead',lead_minutes,'learned',` + visibleAdaptations + `,'hoursSet',hours_set,'days',days,'start',starts,'end',ends,'areas',areas,'signIn',sign_in,'loginCodes',login_codes,'researchTeam',research_team,'quietStart',quiet_start,'quietEnd',quiet_end) FROM attention_settings)`

// SQL receives a wall time in the installation's zone. Avoid mixing the
// database host timezone, a travelling phone and the owner's business clock.
func wall(now time.Time) string { return now.Format("2006-01-02 15:04:05") }

// attentionAllowed is for reminders and notices with their own time. A timely
// one may pass the batching rules, but the work window still holds it. Only an
// update judged important passes that, see attention_allowed.
func attentionAllowed(ctx context.Context, tx pgx.Tx, topic, area string, at time.Time, timely bool) (bool, error) {
	var open bool
	err := tx.QueryRow(ctx, `SELECT attention_allowed(area,$3::text::timestamp,$4 AND coalesce(cfg.areas->area->>'mode','')<>'work')
 FROM attention_settings cfg, coalesce(nullif(topic_area($1),''),$2) area`, topic, area, wall(at), timely).Scan(&open)
	return open, err
}

// Removing a rule also forgets an area nobody uses. Work and personal always
// stay, because setup and corrections refer to them by name.
const areaInUse = `($2::text IN ('work','personal')
 OR EXISTS(SELECT FROM topics WHERE context_area=$2)
 OR EXISTS(SELECT FROM memory_records WHERE area=$2)
 OR EXISTS(SELECT FROM brief_plans WHERE area=$2)
 OR EXISTS(SELECT FROM notification_areas WHERE area=$2)
 OR EXISTS(SELECT FROM mcp_area_choices WHERE area=$2)
 OR EXISTS(SELECT FROM repository_areas WHERE area=$2)
 OR EXISTS(SELECT FROM connector_accounts WHERE owner_context->>'area'=$2))`

func changeAttention(ctx context.Context, tx pgx.Tx, rev int64, c agenttools.AttentionEdit) error {
	return applyAttention(ctx, tx, rev, c, SchedulePolicy{})
}
func applyAttention(ctx context.Context, tx pgx.Tx, rev int64, c agenttools.AttentionEdit, policy SchedulePolicy) error {
	if !c.Valid() || c.Account != "" || c.Mode == "classify" || c.Mode == "today" || rev < 1 {
		return ErrWorkInvalid
	}
	var changed int64
	if c.Mode == "meeting" {
		tag, err := tx.Exec(ctx, "UPDATE attention_settings SET lead_minutes=$2,lead_fixed=true,rev=rev+1 WHERE rev=$1", rev, c.Minutes)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrWorkChanged
		}
		_, err = tx.Exec(ctx, "DELETE FROM adaptations WHERE kind='meeting'")
		return err
	}
	if c.Mode == "quiet" {
		tag, err := tx.Exec(ctx, "UPDATE attention_settings SET quiet_start=$2,quiet_end=$3,rev=rev+1 WHERE rev=$1", rev, c.Start, c.End)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrWorkChanged
		}
		return err
	}
	if when, ok := c.SignIn(); ok {
		tag, err := tx.Exec(ctx, "UPDATE attention_settings SET sign_in=$2,rev=rev+1 WHERE rev=$1", rev, when)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrWorkChanged
		}
		return err
	}
	if c.Mode == "priority" || c.Mode == "normal" {
		tag, err := tx.Exec(ctx, "UPDATE attention_settings SET rev=rev+1 WHERE rev=$1", rev)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrWorkChanged
		}
		subject := strings.ToLower(c.Person)
		if _, err := tx.Exec(ctx, "DELETE FROM adaptations WHERE kind='priority' AND subject=$1", subject); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO adaptations(kind,subject,positive,pinned) VALUES('priority',$1,$2,true)`, subject, c.Mode == "priority")
		return err
	}
	if c.Mode == "hours" {
		tag, err := tx.Exec(ctx, "UPDATE attention_settings SET days=$2,starts=$3,ends=$4,hours_set=true,rev=rev+1 WHERE rev=$1", rev, c.Days, c.Start, c.End)
		if err != nil {
			return err
		}
		changed = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, `UPDATE attention_settings SET areas=CASE WHEN $4 AND NOT `+areaInUse+` THEN areas-$2::text
 ELSE jsonb_set(areas,ARRAY[$2::text],$3) END,rev=rev+1 WHERE rev=$1`, rev, c.Area, AreaRule{Mode: c.Mode, Digest: c.Digest}, c.Mode == "anytime")
		if err != nil {
			return err
		}
		changed = tag.RowsAffected()
	}
	if changed != 1 {
		return ErrWorkChanged
	}
	if c.Mode == "hours" {
		if _, err := tx.Exec(ctx, "DELETE FROM adaptations WHERE kind='hours'"); err != nil {
			return err
		}
		if policy.zone != nil {
			return alignBriefs(ctx, tx, policy.now().In(policy.zone), c.Days, c.Start, c.End)
		}
	}
	return nil
}

// An account-bound match wins over a guess. Conflicting labels must not
// grant access to either area's memories.
func (item wakeItem) deliveryArea(guess string) string {
	area := ""
	for _, link := range item.Links {
		if link.Area == "" {
			continue
		}
		if area != "" && area != link.Area {
			return ""
		}
		area = link.Area
	}
	if area == "" && agenttools.AreaName(item.AccountArea) {
		return item.AccountArea
	}
	// The owner kept this source out of every area. A guess cannot undo that.
	if item.noArea {
		return area
	}
	if area == "" && agenttools.AreaName(guess) {
		return guess
	}
	return area
}

func (s *Store) releaseQuestions(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	local := wall(now.In(s.schedule.zone))
	const eligible = ` FROM attention_waiting h WHERE attention_allowed(topic_area(h.topic_id),$1::text::timestamp,false)
 AND NOT (SELECT paused FROM chat_automation)`
	var ready bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1"+eligible+")", local).Scan(&ready); err != nil || !ready {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, "SELECT h.message_id::text,h.topic_id::text"+eligible+" ORDER BY h.message_id LIMIT 20", local)
		if err != nil {
			return false, err
		}
		type row struct{ ID, Topic string }
		items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			return false, err
		}
		for _, item := range items {
			if _, err = tx.Exec(ctx, "DELETE FROM attention_waiting WHERE message_id=$1", item.ID); err != nil {
				return false, err
			}
			seq, err := publish(ctx, tx, item.ID, nil)
			if err != nil {
				return false, err
			}
			if _, err = tx.Exec(ctx, "UPDATE chat_entries SET seq=$2 WHERE message_id=$1", item.ID, seq); err != nil {
				return false, err
			}
			if _, err = tx.Exec(ctx, "UPDATE topics SET last_reply_seq=$2 WHERE id=$1 AND in_workspace", item.Topic, seq); err != nil {
				return false, err
			}
			if err = queueAlert(ctx, tx, item.ID, "update"); err != nil {
				return false, err
			}
		}
		return len(items) > 0, nil
	})
}

// Only the owner-facing workspace lists matches. The model gets no global
// inventory of accounts, addresses or resource identifiers.
type NotificationArea struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Label  string `json:"label"`
	Area   string `json:"area"`
}

const notificationAreas = `(SELECT jsonb_agg(jsonb_build_object('id',r.id,'source',r.connector,
    'label',coalesce(w.title,regexp_replace(r.subject,'^from:','')),'area',r.area)
    ORDER BY r.connector,r.subject) FROM notification_areas r
    JOIN connector_accounts a ON a.id=r.connector AND a.account=r.account
    LEFT JOIN home_watches w ON 'watch:'||w.id::text=r.subject)`

func clearNotificationArea(ctx context.Context, tx pgx.Tx, id string, rev int64) error {
	tag, err := tx.Exec(ctx, `WITH removed AS (DELETE FROM notification_areas WHERE id=$1 RETURNING id)
      UPDATE attention_settings SET rev=rev+1 WHERE rev=$2 AND EXISTS(SELECT FROM removed)`, id, rev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Resolve the subject from the actual quoted alert or a scoped receipt
// opened on this turn. Recheck visibility and account before committing.
func (j *Job) classifyNotification(ctx context.Context, tx pgx.Tx, c agenttools.AttentionEdit) error {
	if !c.Valid() || c.Alert != "reply" && (!j.main || j.attempt == "") {
		return ErrWorkInvalid
	}
	tag, err := tx.Exec(ctx, `WITH matched AS (
      SELECT e.connector,e.account,p.subject FROM owner_evidence x
      JOIN connector_events e ON x.source='notice/'||e.id::text AND e.message_id=x.message_id
      JOIN wake_preferences p ON p.id=e.id
      WHERE x.kind='alerts' AND x.state='delivered' AND x.topic_id=$1 AND x.seq<$2 AND p.subject<>''
        AND (($3='reply' AND EXISTS(SELECT FROM chat_quotes q WHERE q.message_id=$4 AND q.quoted_id=x.message_id))
          OR ($3<>'reply' AND EXISTS(SELECT FROM context_reads r WHERE r.ref::text=$3 AND r.source=x.source
            AND r.signature=x.signature AND r.attempt=$5)))
    ), changed AS (
      INSERT INTO notification_areas(connector,account,subject,area)
      SELECT connector,account,subject,$6 FROM matched
      ON CONFLICT(connector,account,subject) DO UPDATE SET area=excluded.area RETURNING id
    ) UPDATE attention_settings SET rev=rev+1 WHERE rev=$7 AND areas ? $6 AND EXISTS(SELECT FROM changed)`,
		j.topic, j.seq, c.Alert, j.id, j.attempt, c.Area, j.attentionRev)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrWorkChanged
	}
	return err
}

// Only unsolicited, non-urgent suggestions wait. Explicit commitments,
// questions with deadlines, connector approvals and manual requests retain
// their own delivery path. Snoozed or hidden questions do not count. After an
// hour an unanswered question no longer means the owner is in the conversation.
func exchange(ctx context.Context, tx pgx.Tx, topic string) (replying, asking bool, err error) {
	err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT FROM chat_entries ce JOIN messages m ON ce.message_id=m.id
 WHERE m.topic_id=$1 AND ce.state IN ('queued','running') AND m.author='owner'),
 EXISTS(SELECT FROM chat_requests r WHERE r.topic_id=$1 AND `+blockingQuestion+` AND r.created_at>now()-interval '1 hour'
 AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id)
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=r.id AND sn.resume_at>now()))`, topic).Scan(&replying, &asking)
	return replying, asking, err
}

type arrivedUpdate struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// arrivedUpdates lists what connected apps placed into this conversation during
// an exchange, newest first. History holds only the owner's own exchanges, so
// without this the owner could ask about a message that Pip never read.
func arrivedUpdates(ctx context.Context, tx pgx.Tx, topic string, before int64) ([]arrivedUpdate, error) {
	rows, err := tx.Query(ctx, `SELECT m.created_at,left(m.body,600) FROM connector_events e
 JOIN messages m ON m.id=e.message_id JOIN chat_entries c ON c.message_id=m.id
 WHERE m.topic_id=$1 AND e.state='delivered' AND e.reason IN ('interrupted','noted') AND m.erased_at IS NULL AND m.created_at>now()-interval '24 hours'
 AND c.seq<$2 AND c.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat OR b.chat_id=$1),0)
 ORDER BY c.seq DESC LIMIT 4`, topic, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[arrivedUpdate])
}

func conversationBusy(ctx context.Context, tx pgx.Tx, topic string) (bool, error) {
	replying, asking, err := exchange(ctx, tx, topic)
	return replying || asking, err
}

// whileBusy picks what a timely update does in a conversation that is waiting
// for a reply or an answer. Anything unclear waits its turn. A late report
// never interrupts, and a quiet note must not push an open question out of view.
func (d decision) whileBusy(late, asking bool) string {
	switch {
	case d.Busy == "interrupt" && !late, d.Busy == "note" && !asking:
		return d.Busy
	}
	return "queue"
}

// Anchor the morning batch to the owner's workday. A shift without a
// midday break gets its second delivery halfway through the shift.
func workBatch(local time.Time, cfg Attention) time.Time {
	lunch := "12:00"
	if cfg.Start >= lunch || cfg.End <= lunch {
		start, _ := time.Parse("15:04", cfg.Start)
		end, _ := time.Parse("15:04", cfg.End)
		lunch = start.Add(end.Sub(start) / 2).Format("15:04")
	}
	morning := nextBrief(local, cfg.Start, cfg.Days)
	if midday := nextBrief(local, lunch, cfg.Days); midday.Before(morning) {
		return midday
	}
	return morning
}
