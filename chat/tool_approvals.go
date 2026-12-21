package chat

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/push"
)

// Summary for authorized clients. Arguments are available only when the
// owner opens the full review. Neither model input nor push includes them.
type ToolApproval struct {
	ID      string    `json:"id"`
	Topic   string    `json:"topicId"`
	Origin  string    `json:"originId,omitempty"`
	Service string    `json:"service"`
	Label   string    `json:"label"`
	Title   string    `json:"title"`
	Detail  string    `json:"detail,omitempty"`
	State   string    `json:"state"`
	Expires time.Time `json:"expires"`
}

func NewApprovalID() string { return newID() }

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
	pending := map[string]ToolApproval{}
	for _, r := range s.Approvals(ctx) {
		if r.State == "pending" && r.Expires.After(now) {
			key := r.Origin
			if key == "" {
				key = r.ID
			}
			if prior, ok := pending[key]; !ok || r.Expires.Before(prior.Expires) {
				pending[key] = r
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
	for key, r := range pending {
		if d[key] == nil {
			d[key] = map[string]approvalAttempt{}
		}
		for _, dev := range devices {
			prev := d[key][dev.ID]
			if prev.tries >= 5 || prev.next.After(now) {
				continue
			}
			loc, err := time.LoadLocation(dev.Zone)
			if err != nil || dev.Quiet && (SchedulePolicy{zone: loc, start: 21 * 60, end: 450}).quiet(now) {
				continue
			}
			var attempt string
			err = s.db.QueryRow(ctx, `INSERT INTO push_attempts(notice_id,review_device)
    SELECT $1,$4 FROM topics t WHERE t.id=$2 AND (t.is_chat OR t.in_workspace) AND t.state='active'
    AND attention_allowed(topic_area(t.id),$3::text::timestamp,false)
    AND EXISTS(SELECT FROM push_devices WHERE id=$4 AND token=$5)
    AND ($6='' OR EXISTS (SELECT FROM chat_entries e WHERE e.message_id=$1 AND e.state='completed'))
    ON CONFLICT DO NOTHING RETURNING id::text`, key, r.Topic, wall(now.In(s.schedule.zone)), dev.ID, dev.Token, r.Origin).Scan(&attempt)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			// The web review may have settled while this device was being checked.
			current := false
			for _, item := range s.Approvals(ctx) {
				if item.ID == r.ID && item.State == "pending" && item.Expires.After(s.schedule.now()) {
					current = true
					break
				}
			}
			if !current {
				_, err = s.db.Exec(ctx, "UPDATE push_attempts SET outcome='retry' WHERE id=$1", attempt)
				return err
			}
			outcome := send(ctx, push.Alert{Token: dev.Token, ReviewID: r.ID, TopicID: r.Topic, ChatID: dev.Chat, Kind: "tool", Expires: r.Expires})
			prev.tries++
			prev.next = now.Add(time.Second * time.Duration(1<<prev.tries))
			if outcome != push.Retry {
				prev.tries = 5
			}
			d[key][dev.ID] = prev
			if outcome == push.Unregistered {
				if _, err = s.db.Exec(ctx, "DELETE FROM push_devices WHERE id=$1 AND token=$2", dev.ID, dev.Token); err != nil {
					return err
				}
			}
			status := map[push.Outcome]string{push.Sent: "accepted", push.Retry: "retry", push.Rejected: "rejected", push.Unregistered: "unregistered"}[outcome]
			_, err = s.db.Exec(ctx, "UPDATE push_attempts SET outcome=$2 WHERE id=$1", attempt, status)
			return err
		}
	}
	return nil
}
