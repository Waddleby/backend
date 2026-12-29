package chat

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/push"
)

type approvalAttempt struct {
	tries int
	next  time.Time
}

// Retry pacing is local. A durable per-device claim prevents duplicate
// notifications across restarts and while sibling actions settle.
type approvalDelivery map[string]map[string]approvalAttempt

func (d approvalDelivery) sendOne(ctx context.Context, s *Store, send sendAlert) error {
	if s.Approvals == nil {
		return nil
	}
	now := s.schedule.now()
	approvals, err := s.Approvals.Prompts(ctx)
	if err != nil {
		return err
	}
	pending, reminders := map[string]Prompt{}, map[string]Prompt{}
	for _, r := range approvals {
		if r.State == "pending" && r.Expires.After(now) {
			key := r.Group
			if key == "" {
				key = r.ID
			}
			if prior, ok := pending[key]; !ok || r.Expires.Before(prior.Expires) {
				pending[key] = r
			}
			if prior, ok := reminders[key]; !r.Remind.IsZero() && (!ok || r.Remind.Before(prior.Remind)) {
				reminders[key] = r
			}
		}
	}
	for id := range d {
		if _, ok := pending[id]; !ok {
			delete(d, id)
		}
	}
	if len(pending) == 0 || s.schedule.quiet(now) {
		return nil
	}
	type device struct {
		ID, Token, Zone string
		Quiet           bool
		Chat            string
	}
	rows, err := s.db.Query(ctx, `SELECT d.id::text,d.token,d.zone,d.quiet,t.id::text FROM push_devices d CROSS JOIN topics t WHERE t.is_chat AND NOT (SELECT paused FROM chat_automation)`)
	if err != nil {
		return err
	}
	devices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[device])
	if err != nil {
		return err
	}
	type alert struct {
		key  string
		last bool
		Prompt
	}
	var alerts []alert
	for key, r := range pending {
		alerts = append(alerts, alert{key, false, r})
	}
	for key, r := range reminders {
		alerts = append(alerts, alert{key, true, r})
	}
	for _, r := range alerts {
		key := r.key
		if d[key] == nil {
			d[key] = map[string]approvalAttempt{}
		}
		for _, dev := range devices {
			if r.last && !s.schedule.remindNow(now, r.Remind, dev.Zone, dev.Quiet) {
				continue
			}
			slot := dev.ID
			if r.last {
				slot += "/last"
			}
			prev := d[key][slot]
			if prev.tries >= 5 || prev.next.After(now) {
				continue
			}
			until, err := s.schedule.deviceQuiet(now, dev.Zone, dev.Quiet)
			if err != nil || !until.IsZero() {
				continue
			}
			var attempt string
			// A reminder has an ID of its own, derived from the first alert. It
			// only follows one that arrived a while ago.
			err = s.db.QueryRow(ctx, `INSERT INTO push_attempts(notice_id,review_device)
    SELECT CASE WHEN $7 THEN md5($1::uuid::text||'/last')::uuid ELSE $1::uuid END,$4 FROM topics t WHERE t.id=$2 AND (t.is_chat OR t.in_workspace) AND t.state='active'
    AND attention_allowed(topic_area(t.id),$3::text::timestamp,false)
    AND EXISTS(SELECT FROM push_devices WHERE id=$4 AND token=$5)
    AND ($6='' OR EXISTS (SELECT FROM chat_entries e WHERE e.message_id=$1 AND (e.state='completed' OR e.moved_at IS NOT NULL)))
    AND (NOT $7 OR EXISTS(SELECT FROM push_attempts WHERE notice_id=$1 AND review_device=$4 AND outcome='accepted' AND started_at<$8::timestamptz-interval '1 hour'))
    ON CONFLICT DO NOTHING RETURNING id::text`, key, r.Topic, wall(now.In(s.schedule.zone)), dev.ID, dev.Token, r.Group, r.last, now).Scan(&attempt)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			// The web review may have settled while this device was being checked.
			latest, err := s.Approvals.Prompt(ctx, r.ID)
			if err != nil || latest.State != "pending" || !latest.Expires.After(s.schedule.now()) {
				_, err = s.db.Exec(ctx, "UPDATE push_attempts SET outcome='retry' WHERE id=$1", attempt)
				return err
			}
			outcome := send(ctx, push.Alert{Token: dev.Token, PromptID: r.ID, TopicID: r.Topic, ChatID: dev.Chat, Kind: "tool", Expires: r.Expires, Reminder: r.last})
			prev.tries++
			prev.next = now.Add(time.Second * time.Duration(1<<prev.tries))
			if outcome != push.Retry {
				prev.tries = 5
			}
			d[key][slot] = prev
			if outcome == push.Unregistered {
				if _, err = s.db.Exec(ctx, "DELETE FROM push_devices WHERE id=$1 AND token=$2", dev.ID, dev.Token); err != nil {
					return err
				}
			}
			_, err = s.db.Exec(ctx, "UPDATE push_attempts SET outcome=$2 WHERE id=$1", attempt, outcome.Receipt())
			return err
		}
	}
	return nil
}

// remindNow reports whether the one reminder of an approval is due on a
// device. If it falls into quiet hours, it comes shortly before they start.
func (p SchedulePolicy) remindNow(now, at time.Time, zone string, on bool) bool {
	if !now.Before(at) {
		return true
	}
	quiet := func(t time.Time) bool {
		until, err := p.deviceQuiet(t, zone, on)
		return p.quiet(t) || err == nil && !until.IsZero()
	}
	return at.Sub(now) < 12*time.Hour && quiet(at) && quiet(now.Add(30*time.Minute))
}
