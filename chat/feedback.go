package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// The owner chooses the preference. Resolve its scope from the stored event,
// never from a caller-supplied provider account or entity.
func (c WorkChange) feedback(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Title != "" || c.At != "" || c.Answer != "" || c.Cooldown != "" {
		return ErrWorkInvalid
	}
	switch c.Status {
	case "helpful", "quiet", "less", "repeat", "mute", "reset":
	default:
		return ErrWorkInvalid
	}
	var source, account, subject string
	var rev int64
	err := tx.QueryRow(ctx, `SELECT e.connector,e.account,p.subject,coalesce(old.revision,0) FROM connector_events e JOIN wake_preferences p USING(id)
	LEFT JOIN notification_preferences old ON old.connector=e.connector AND old.account=e.account AND old.subject=p.subject
 JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 WHERE e.id=$1 AND e.state IN ('delivered','deferred','silent') AND p.subject<>''`, c.Target).Scan(&source, &account, &subject, &rev)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && c.Rev != 0 && c.Rev != rev {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Status == "reset" {
		if _, err = tx.Exec(ctx, "DELETE FROM missed_updates WHERE connector=$1 AND account=$2 AND subject=$3", source, account, subject); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "DELETE FROM delivery_feedback WHERE connector=$1 AND account=$2 AND subject=$3", source, account, subject); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "DELETE FROM quiet_samples WHERE connector=$1 AND account=$2 AND subject=$3", source, account, subject); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM notification_preferences WHERE connector=$1 AND account=$2 AND subject=$3`, source, account, subject)
		return err
	}
	// A positive delivery preference also rates the specific update.
	// Changing delivery timing must leave the separate result rating alone.
	if c.Status == "helpful" {
		if err := rateUpdate(ctx, tx, c.Target, c.Status); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO notification_preferences(connector,account,subject,event_id,choice,revision)
 SELECT $1,$2,$3,$4,$5,head+1 FROM sync_clock WHERE singleton
 ON CONFLICT(connector,account,subject) DO UPDATE SET choice=excluded.choice,event_id=excluded.event_id,revision=excluded.revision`, source, account, subject, c.Target, c.Status)
	if err != nil || c.Status != "mute" {
		return err
	}
	// A finding can depend on a muted record from another connector.
	// Retire the pending work now so a later unmute cannot revive it.
	_, err = tx.Exec(ctx, `WITH dismissed AS (
	 UPDATE connector_events e SET state='silent',reason='muted',body='',finished_at=now()
	 FROM wake_preferences p WHERE e.id=p.id AND e.state IN ('queued','deferred')
	 AND (e.connector=$1 AND e.account=$2 AND p.subject=$3
	      OR e.state='deferred' AND e.stage='investigate' AND EXISTS(
	        SELECT FROM event_findings f JOIN investigation_resources r
	          ON f.members @> jsonb_build_array(jsonb_build_object('source',r.source,'account',r.account,'resource',r.resource))
	        WHERE f.event_id=e.id AND r.source=$1 AND r.account=$2 AND NOT r.enabled
	        AND (r.resource=$3 OR r.source ~ `+googleAccounts+` AND r.resource LIKE 'mail:%'
	             AND 'from:'||split_part(r.observation->>'state',' · ',1)=$3)))
	 RETURNING e.id
	), removed AS (
	 DELETE FROM brief_items WHERE kind='event' AND source_id IN(SELECT id FROM dismissed) RETURNING source_id
	)
	 UPDATE notice_decisions SET outcome='withdrawn',reason='muted'
	 WHERE source_id IN(SELECT source_id FROM removed) AND released_at IS NULL`, source, account, subject)
	if err != nil {
		return err
	}
	_, err = retireStale(ctx, tx)
	return err
}

// The owner can also say which updates were worth it. Accept that only for an
// update found or quoted in this turn that really reached them. A rating is a
// hint, so one that no longer applies is dropped instead of failing the reply.
func (j *Job) rateReceived(ctx context.Context, tx pgx.Tx, p agenttools.Proposal) error {
	if !j.interactive || j.scheduled || j.callback != "" || j.file != nil || j.task != "" || currentOnly(j.owner) || !strings.Contains(j.owner, p.Detail) || p.Target != "reply" && (!j.main || j.attempt == "") {
		return ErrWorkInvalid
	}
	_, err := tx.Exec(ctx, `INSERT INTO delivery_feedback(event_id,connector,account,subject,rating,revision)
      SELECT DISTINCT e.id,e.connector,e.account,w.subject,$6,(SELECT head+1 FROM sync_clock)
      FROM owner_evidence x JOIN notice_decisions n ON x.source='notice/'||n.source_id AND n.kind='event'
      JOIN connector_events e ON e.id=n.source_id JOIN wake_preferences w ON w.id=e.id
      WHERE x.kind='alerts' AND x.topic_id=$1 AND x.seq<$2 AND w.subject<>''
        AND (x.state='delivered' OR x.state='deferred' AND n.released_at IS NOT NULL)
        AND (($3='reply' AND EXISTS(SELECT FROM chat_quotes q WHERE q.message_id=$4 AND q.quoted_id=x.message_id))
          OR ($3<>'reply' AND EXISTS(SELECT FROM context_reads r WHERE r.ref::text=$3 AND r.source=x.source
            AND r.signature=x.signature AND r.attempt=$5)))
      ON CONFLICT(event_id) DO UPDATE SET rating=excluded.rating,rated_at=now(),revision=excluded.revision`,
		j.topic, j.seq, p.Target, j.id, j.attempt, p.State)
	return err
}

func rateUpdate(ctx context.Context, tx pgx.Tx, id, rating string) error {
	_, err := tx.Exec(ctx, `INSERT INTO delivery_feedback(event_id,connector,account,subject,rating,revision)
 SELECT e.id,e.connector,e.account,p.subject,$2,(SELECT head+1 FROM sync_clock) FROM connector_events e JOIN wake_preferences p USING(id) WHERE e.id=$1 AND p.subject<>''
 ON CONFLICT(event_id) DO UPDATE SET rating=excluded.rating,rated_at=now(),revision=excluded.revision`, id, rating)
	return err
}

func applyPreference(choice string, repeat bool, d decision) (decision, string) {
	if choice == "mute" {
		return decision{Decision: "silent"}, "muted"
	}
	if d.Decision == "urgent" {
		return d, ""
	}
	if choice == "repeat" && !repeat {
		return decision{Decision: "silent"}, "await_repeat"
	}
	if choice == "less" && repeat && d.Decision == "notify" {
		d.Decision = "background"
		return d, "frequency"
	}
	if choice == "quiet" && d.Decision == "notify" {
		d.Decision = "background"
		return d, "less_often"
	}
	return d, ""
}

// Counts are scoped to a resource on the currently connected account.
// A signal may affect ranking. It is never an authorization or a rule.
type signals struct {
	Investigated int `json:"investigated,omitzero"`
	Findings     int `json:"findings,omitzero"`
	Missed       int `json:"missed,omitzero"`
	Useful       int `json:"useful,omitzero"`
	Occurrences  int `json:"occurrences,omitzero"`
	Dismissed    int `json:"dismissed,omitzero"`
	Accepted     int `json:"accepted,omitzero"`
	Declined     int `json:"declined,omitzero"`
}

func attachSignals(ctx context.Context, tx pgx.Tx, items []wakeItem) error {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	rows, err := tx.Query(ctx, `SELECT e.id::text,
 (SELECT count(*) FROM connector_events h WHERE h.account=e.account AND h.connector=e.connector AND h.watch_id IS NOT DISTINCT FROM e.watch_id AND (CASE WHEN e.mail_sender IS NULL THEN h.resource_id=e.resource_id ELSE h.mail_sender=e.mail_sender END) AND h.received_at BETWEEN now()-interval '30 days' AND e.received_at AND h.reason IS DISTINCT FROM 'replaced'),
 (SELECT count(*) FROM delivery_feedback f WHERE f.account=e.account AND f.connector=e.connector AND f.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id) AND f.rated_at>=now()-interval '30 days' AND f.rating='dismissed'),
 (SELECT count(*) FROM delivery_feedback f WHERE f.account=e.account AND f.connector=e.connector AND f.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id) AND f.rated_at>=now()-interval '30 days' AND f.rating='helpful'),
 count(*) FILTER(WHERE w.state='completed'),count(*) FILTER(WHERE w.state='declined'),
 (SELECT count(*) FROM connector_events prior JOIN wake_preferences wp ON wp.id=prior.id
    WHERE prior.connector=e.connector AND prior.account=e.account AND wp.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id)
     AND prior.stage='investigate' AND prior.finished_at>=now()-interval '30 days' AND prior.state IN ('silent','delivered','deferred')),
 (SELECT count(*) FROM connector_events prior JOIN wake_preferences wp ON wp.id=prior.id
    WHERE prior.connector=e.connector AND prior.account=e.account AND wp.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id)
     AND prior.stage='investigate' AND prior.finished_at>=now()-interval '30 days' AND prior.state IN ('delivered','deferred') AND EXISTS(SELECT FROM event_findings ef WHERE ef.event_id=prior.id)),
 (SELECT count(*) FROM missed_updates mi WHERE mi.account=e.account AND mi.connector=e.connector AND mi.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id) AND mi.recorded_at>=now()-interval '30 days')
 FROM connector_events e LEFT JOIN (connector_writes w JOIN chat_requests r ON r.id=w.request_id)
 ON w.account=e.account AND w.connector=e.connector AND w.changed_at>now()-interval '30 days' AND r.proposal->>'destination'=coalesce(e.mail_sender,e.resource_id)
 WHERE e.id=ANY($1::uuid[]) AND e.resource_id<>'' GROUP BY e.id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var stats signals
		if err = rows.Scan(&id, &stats.Occurrences, &stats.Dismissed, &stats.Useful, &stats.Accepted, &stats.Declined, &stats.Investigated, &stats.Findings, &stats.Missed); err != nil {
			return err
		}
		for i := range items {
			if items[i].ID == id {
				items[i].Signals = stats
			}
		}
	}
	return rows.Err()
}
func (s signals) explain(d decision, choice string) (string, string) {
	clean := func(v string) string {
		if len(v) > 320 || strings.ContainsAny(v, "\r\n\x00") || strings.Contains(v, "://") {
			return ""
		}
		return strings.TrimSpace(v)
	}
	why := clean(d.Why)
	if why == "" && s.Missed > 0 {
		why = "You marked a similar update as missed."
	}
	if why == "" && choice == "helpful" {
		why = "You marked this source as helpful."
	}
	if s.Occurrences < 3 || choice != "" {
		return why, ""
	}
	fact := fmt.Sprintf("Seen %d times in the last 30 days.", s.Occurrences)
	idea := clean(d.Suggestion)
	if s.Dismissed >= 2 && idea == "" {
		idea = "Consider sending these updates to your morning brief."
	}
	return strings.TrimSpace(why + " " + fact), idea
}

// Ratings describe a result. They never change a delivery rule, grant
// permission, or run a new search. Only the owner API can call this method.
func (c WorkChange) rate(ctx context.Context, tx pgx.Tx) error {
	if c.fromProposal || c.Target == "" || c.Answer != "" || c.Title != "" || c.At != "" || c.Cooldown != "" ||
		c.Status != "helpful" && c.Status != "dismissed" && c.Status != "reset" {
		return ErrWorkInvalid
	}
	if c.Action == "rate_research" {
		choice := c.Status
		if choice == "reset" {
			choice = ""
		}
		tag, err := tx.Exec(ctx, `UPDATE chat_schedule_runs r SET rating=$2,rating_rev=(SELECT head+1 FROM sync_clock)
          WHERE r.id=$1 AND r.rating_rev=$3 AND EXISTS(SELECT FROM research_response WHERE id=r.id)`, c.Target, choice, c.Rev)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrWorkChanged
		}
		return err
	}
	var rev int64
	err := tx.QueryRow(ctx, `SELECT coalesce(f.revision,0)
        FROM connector_events e JOIN wake_preferences p USING(id)
        JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
        LEFT JOIN delivery_feedback f ON f.event_id=e.id
        WHERE e.id=$1 AND e.state IN ('delivered','deferred') AND p.subject<>''`, c.Target).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && rev != c.Rev {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if c.Status == "reset" {
		_, err = tx.Exec(ctx, "DELETE FROM delivery_feedback WHERE event_id=$1", c.Target)
		return err
	}
	return rateUpdate(ctx, tx, c.Target, c.Status)
}

type ResearchRating struct {
	ID      string `json:"id"`
	Topic   string `json:"topicId"`
	Message string `json:"messageId"`
	Detail  string `json:"detail"`
	Rating  string `json:"rating"`
	Rev     int64  `json:"rev"`
	Brief   bool   `json:"brief"`
}

const researchRatings = `(SELECT jsonb_agg(jsonb_build_object('id',r.id,'topicId',r.topic_id,'messageId',r.message_id,'detail',r.detail,
    'rating',r.rating,'rev',r.rating_rev,'brief',coalesce(s.prefer_brief,false)) ORDER BY r.created_at DESC,r.id)
    FROM research_response r LEFT JOIN research_signals s USING(topic_id))`

type researchSignals struct {
	Useful    int  `json:"useful"`
	Dismissed int  `json:"dismissed"`
	Chosen    int  `json:"chosen"`
	Brief     bool `json:"preferBrief,omitzero"`
}

func recentResearch(ctx context.Context, tx pgx.Tx, topic string) (researchSignals, error) {
	var result researchSignals
	err := tx.QueryRow(ctx, `SELECT useful,dismissed,chosen,prefer_brief FROM research_signals WHERE topic_id=$1`, topic).
		Scan(&result.Useful, &result.Dismissed, &result.Chosen, &result.Brief)
	if errors.Is(err, pgx.ErrNoRows) {
		return researchSignals{}, nil
	}
	return result, err
}
