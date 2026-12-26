package chat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/push"
)

func (s *Store) EnablePush() { s.pushEnabled = true }

func (s *Store) RegisterPush(ctx context.Context, data []byte) (Page, error) {
	var r struct {
		Availability string `json:"availability,omitempty"`
		Chat         string `json:"chatId"`
		Device       string `json:"deviceId"`
		Token        string `json:"token"`
		Quiet        bool   `json:"quiet"`
		Zone         string `json:"zone"`
	}
	if json.Unmarshal(data, &r, json.RejectUnknownMembers(true)) != nil || !ValidID(r.Chat) || !ValidID(r.Device) || len(r.Zone) > 128 {
		return Page{}, ErrWorkInvalid
	}
	p := Page{Mode: ProtocolMode, Messages: []Message{}, PushEnabled: s.pushEnabled}
	if err := s.db.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&p.ChatID); err != nil {
		return Page{}, err
	}
	if p.ChatID != r.Chat {
		return Page{}, ErrChanged
	}
	if r.Availability != "" && (r.Token == "" || r.Availability != "idle" && r.Availability != "active" && r.Availability != "busy") {
		return Page{}, ErrWorkInvalid
	}
	if r.Token == "" {
		_, err := s.db.Exec(ctx, "DELETE FROM push_devices WHERE id=$1", r.Device)
		return p, err
	}
	if !s.pushEnabled {
		return Page{}, ErrWorkInvalid
	}
	token, ok := push.DeviceToken(r.Token)
	if !ok {
		return Page{}, ErrWorkInvalid
	}
	if _, err := time.LoadLocation(r.Zone); err != nil {
		return Page{}, ErrWorkInvalid
	}
	err := s.withClock(ctx, "push", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM push_devices WHERE lower(token)=$1 AND id<>$2", token, r.Device); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO push_devices(id,token,quiet,zone,adaptive,preferred_until,defer_until)
 VALUES($1,$2,$3,$4,$5::text<>'',CASE WHEN $5='active' THEN now()+interval '150 seconds' END, CASE WHEN $5='busy' THEN now()+interval '150 seconds' END)
 ON CONFLICT(id) DO UPDATE SET token=excluded.token,quiet=excluded.quiet,zone=excluded.zone,updated_at=now(),adaptive=excluded.adaptive,preferred_until=excluded.preferred_until,defer_until=excluded.defer_until`, r.Device, token, r.Quiet, r.Zone, r.Availability)
		return err
	})
	return p, err
}

type sendAlert func(context.Context, push.Alert) push.Outcome

func (s *Store) DeliverPush(ctx context.Context, send sendAlert) error {
	reviews := approvalDelivery{}
	for ctx.Err() == nil {
		if err := reviews.sendOne(ctx, s, send); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("push", err)
		}
		if err := s.deliverOne(ctx, send); err != nil && ctx.Err() == nil {
			s.Metrics.Warn("push", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (s *Store) deliverOne(ctx context.Context, send sendAlert) error {
	var a push.Alert
	var device, zone, state, category string
	var attempts int
	var quiet, preferred bool
	// Reserve briefly, then release the SQL connection before contacting APNs.
	err := s.db.QueryRow(ctx, `WITH next AS (
  SELECT coalesce(request_id,message_id) AS id,device_id,routing.important FROM chat_push
 JOIN push_devices choice ON choice.id=device_id
 CROSS JOIN LATERAL (SELECT EXISTS(SELECT FROM connector_events WHERE message_id=chat_push.message_id AND important)
    OR EXISTS(SELECT FROM meeting_notices WHERE message_id=chat_push.message_id)
    OR EXISTS(SELECT FROM departures WHERE message_id=chat_push.message_id)
    OR EXISTS(SELECT FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id WHERE r.message_id=chat_push.message_id AND s.kind='reminder')
    OR EXISTS(SELECT FROM commitment_notices WHERE message_id=chat_push.message_id) AS important) routing
 WHERE due_at<=now()
 AND (kind IN ('approval','urgent') OR choice.defer_until IS NULL OR choice.defer_until<=now()
 OR routing.important OR EXISTS(SELECT FROM chat_requests q WHERE q.message_id=chat_push.message_id AND q.state='pending'))
 AND (kind='urgent' OR attention_allowed(
   coalesce((SELECT a.area FROM matched_notification_areas a JOIN connector_events e ON e.id=a.id WHERE e.message_id=chat_push.message_id AND e.state='delivered' LIMIT 1),
      nullif(topic_area(coalesce((SELECT topic_id FROM chat_requests WHERE id=chat_push.request_id),
       (SELECT topic_id FROM messages WHERE id=chat_push.message_id))),''),
      (SELECT content->>'area' FROM chat_briefs WHERE message_id=chat_push.message_id),
      (SELECT notice_area FROM connector_events WHERE message_id=chat_push.message_id LIMIT 1),''),
   $1::text::timestamp,routing.important)
   AND NOT EXISTS(SELECT FROM snoozed_attention sn
    WHERE sn.target=chat_push.request_id OR sn.message_id=chat_push.message_id))
 ORDER BY (kind='urgent') DESC,(kind='approval') DESC,coalesce(choice.preferred_until>now(),false) DESC,due_at LIMIT 1 FOR UPDATE OF chat_push SKIP LOCKED
 ) UPDATE chat_push p SET due_at=now()+interval '1 minute',attempts=attempts+1
 FROM next n,push_devices d
 WHERE coalesce(p.request_id,p.message_id)=n.id AND p.device_id=n.device_id AND d.id=p.device_id
 RETURNING coalesce(p.request_id::text,''),coalesce(p.message_id::text,''),p.kind,d.id::text,d.token,d.zone,d.quiet,p.attempts,NOT n.important AND coalesce(d.preferred_until>now(),false),
 CASE WHEN EXISTS(SELECT FROM booking_status g JOIN chat_requests r ON r.id=g.request_id WHERE r.message_id=p.message_id AND g.reason<>'') THEN 'stale'
 WHEN EXISTS(SELECT FROM chat_schedule_runs r JOIN chat_schedules sc ON sc.id=r.schedule_id WHERE r.message_id=p.message_id AND (NOT `+currentMonitorAlert+` OR sc.kind<>'reminder' AND r.limits_rev<>(SELECT limits_rev FROM topics WHERE id=sc.topic_id))) THEN 'stale'
 WHEN EXISTS(SELECT FROM connection_notices n WHERE n.message_id=p.message_id AND NOT EXISTS(SELECT FROM connection_health h WHERE h.incident=n.incident)) THEN 'stale'
 WHEN EXISTS(SELECT FROM commitment_notices n JOIN chat_commitments c ON c.id=n.commitment_id WHERE n.message_id=p.message_id AND (c.state NOT IN ('waiting','due') OR c.notice_id IS DISTINCT FROM p.message_id OR (c.state='waiting' AND (c.due_at<=now() OR (SELECT paused OR initiative<>'Proactive' FROM chat_automation))))) THEN 'stale'
 WHEN EXISTS(SELECT FROM meeting_notices n WHERE n.message_id=p.message_id AND
  (n.starts_at<=now() OR (SELECT paused OR initiative='Quiet' FROM chat_automation) OR NOT EXISTS(
       SELECT FROM investigation_resources r WHERE r.source ~ `+googleAccounts+` AND r.account=n.account AND r.resource=n.resource AND r.version=n.version AND r.fresh AND r.enabled))) THEN 'stale'
 WHEN EXISTS(SELECT FROM departures d WHERE d.message_id=p.message_id AND (d.leave_at<now()-interval '5 minutes' OR (SELECT paused OR initiative='Quiet' FROM chat_automation))) THEN 'stale'
 WHEN EXISTS(SELECT FROM login_codes WHERE message_id=p.message_id AND expires_at<=now()) THEN 'stale'
 WHEN EXISTS(SELECT FROM wake_status WHERE message_id=p.message_id AND reason<>'') THEN 'stale'
 WHEN EXISTS(SELECT FROM messages m JOIN topics t ON m.topic_id=t.id WHERE m.id=p.message_id AND (m.erased_at IS NOT NULL OR t.state<>'active')) THEN 'stale'
 WHEN EXISTS(SELECT FROM chat_requests WHERE message_id=p.message_id) AND NOT EXISTS(SELECT FROM chat_requests WHERE message_id=p.message_id AND state='pending') THEN 'stale'
 WHEN p.kind='brief' AND EXISTS(SELECT FROM brief_sources WHERE message_id=p.message_id)
 AND NOT EXISTS(SELECT FROM brief_sources b JOIN topics t ON t.id=coalesce(
   (SELECT topic_id FROM connector_events WHERE id=b.source_id),
   (SELECT topic_id FROM chat_requests WHERE id=b.source_id),
 (SELECT topic_id FROM chat_tasks WHERE id=b.source_id),
   (SELECT id FROM topics WHERE is_chat AND b.kind='connection'),
   (SELECT topic_id FROM chat_commitments WHERE id=b.source_id),
   (SELECT topic_id FROM chat_schedules WHERE id=b.source_id),
   (SELECT s.topic_id FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id WHERE r.id=b.source_id))
 WHERE b.message_id=p.message_id AND t.state='active' AND (
 b.kind='schedule' AND EXISTS(SELECT FROM chat_schedule_runs r JOIN chat_schedules sc ON sc.id=r.schedule_id
   WHERE r.id=b.source_id AND NOT sc.cancelled AND `+currentMonitorAlert+` AND (sc.expires_at IS NULL OR sc.expires_at>now()))
 OR b.kind='connection' AND EXISTS(SELECT FROM connection_health WHERE incident=b.source_id)
 OR b.kind='commitment' AND EXISTS(SELECT FROM chat_commitments WHERE id=b.source_id AND state='due' AND notice_id IS NOT NULL)
 OR b.kind='obligation' AND EXISTS(SELECT FROM chat_commitments WHERE id=b.source_id AND (state='due' AND notice_id IS NOT NULL OR `+waitingObligation+` AND due_at>now()))
 OR b.kind='upcoming' AND EXISTS(SELECT FROM chat_schedules WHERE id=b.source_id AND NOT cancelled AND due_at>now())
 OR b.kind='progress' AND EXISTS(SELECT FROM chat_tasks WHERE id=b.source_id AND state='done')
 OR b.kind='task' AND EXISTS(SELECT FROM chat_tasks WHERE id=b.source_id AND state IN ('open','failed'))
 OR b.kind='approval' AND EXISTS(SELECT FROM chat_requests r WHERE r.id=b.source_id AND r.state='pending' AND r.proposal->>'tool'='booking_draft' AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>''))
 OR b.kind='decision' AND EXISTS(SELECT FROM chat_requests WHERE id=b.source_id AND state='pending'
 AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=b.source_id AND reason<>'') AND NOT EXISTS(SELECT FROM approval_status WHERE request_id=b.source_id AND reason<>''))
 OR b.kind='event' AND EXISTS(SELECT FROM wake_status WHERE id=b.source_id AND reason='')
 OR b.kind='approval' AND EXISTS(SELECT FROM connector_writes WHERE request_id=b.source_id AND state='pending' AND EXISTS(SELECT FROM approval_status WHERE request_id=b.source_id AND reason='') AND changed_at>now()-interval '24 hours')))
 THEN 'stale' WHEN p.request_id IS NULL THEN 'pending' WHEN NOT EXISTS(SELECT FROM approval_status WHERE request_id=p.request_id AND reason='') THEN 'stale' ELSE (SELECT CASE WHEN now()-changed_at<interval '24 hours' THEN state ELSE 'expired' END FROM connector_writes WHERE request_id=p.request_id) END,
 (SELECT id::text FROM topics WHERE is_chat),coalesce((SELECT topic_id::text FROM messages WHERE id=p.message_id),''),
 CASE WHEN p.kind='brief' AND EXISTS(SELECT FROM chat_briefs WHERE message_id=p.message_id AND period='evening') THEN 'evening'
 WHEN p.kind='brief' AND EXISTS(SELECT FROM meeting_notices WHERE message_id=p.message_id) THEN 'meeting'
 WHEN EXISTS(SELECT FROM login_codes WHERE message_id=p.message_id) THEN 'code'
 WHEN p.kind='update' THEN coalesce(
 (SELECT 'question' FROM chat_requests WHERE message_id=p.message_id AND state='pending' LIMIT 1),
 (SELECT s.kind FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id WHERE r.message_id=p.message_id AND s.kind IN ('research','reminder')),p.kind)
 ELSE p.kind END`, wall(s.schedule.now().In(s.schedule.zone))).Scan(&a.RequestID, &a.MessageID, &a.Kind, &device, &a.Token, &zone, &quiet, &attempts, &preferred, &state, &a.ChatID, &a.TopicID, &category)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if state == "pending" {
		if a.Kind != "urgent" {
			now := s.schedule.now()
			until, err := s.schedule.deviceQuiet(now, zone, quiet)
			if err != nil {
				return err
			}
			if s.schedule.quiet(now) && s.schedule.nextMorning(now).After(until) {
				until = s.schedule.nextMorning(now)
			}
			if !until.IsZero() {
				_, err = s.db.Exec(ctx, "UPDATE chat_push SET due_at=$3,attempts=attempts-1 WHERE coalesce(request_id,message_id)=$1 AND device_id=$2", a.ID(), device, until)
				return err
			}
		}
		a.Kind = category
		var attempt string
		if err = s.db.QueryRow(ctx, "INSERT INTO push_attempts(notice_id) VALUES($1) RETURNING id::text", a.ID()).Scan(&attempt); err != nil {
			return err
		}
		result := send(ctx, a)
		status := result.Receipt()
		if status != "" {
			if _, logErr := s.db.Exec(ctx, "UPDATE push_attempts SET outcome=$2 WHERE id=$1", attempt, status); logErr != nil {
				slog.Warn("push outcome unavailable")
			}
		}
		switch result {
		case push.Sent:
			// Only collapse routine updates after a confirmed handoff to the active device.
			if preferred && (category == "update" || category == "brief" || category == "research" || category == "evening") {
				_, err = s.db.Exec(ctx, `DELETE FROM chat_push p USING push_devices d WHERE p.device_id=d.id AND p.message_id=$1 AND (p.device_id=$2 OR d.adaptive)`, a.MessageID, device)
				return err
			}
		case push.Unregistered:
			_, err = s.db.Exec(ctx, "DELETE FROM push_devices WHERE id=$1 AND token=$2", device, a.Token)
			return err
		case push.Retry:
			if attempts < 5 {
				return nil
			}
			slog.Warn("notification retries exhausted")
		case push.Rejected:
			slog.Warn("notification rejected")
		}
	}
	_, err = s.db.Exec(ctx, "DELETE FROM chat_push WHERE coalesce(request_id,message_id)=$1 AND device_id=$2", a.ID(), device)
	return err
}
