package chat

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"waddleby.local/waddleby/connector"
)

// A missing event is a possible opening, never proof of cancellation.
// Publish only from complete scans, then check every calendar again at display.
func (c *pollClaim) rememberOpenings(ctx context.Context, tx pgx.Tx, prior []connector.Resource, now time.Time) error {
	seen := map[string]bool{}
	var present []string
	for _, r := range c.cursor.Rows {
		a, ok := parseAppointment(r.State, now.Location())
		if r.Excluded || !ok || a.busy {
			seen[r.ID] = true
			present = append(present, r.ID)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM released_windows WHERE ends<=$1 OR (route=$2 AND (principal<>$3 OR revision<>$4 OR resource=ANY($5::text[])))`, now, c.source.ID, c.principal, c.source.Revision, present); err != nil {
		return err
	}
	if c.last == nil {
		return nil
	}
	for _, r := range prior {
		if seen[r.ID] || r.Meeting == nil || r.Excluded {
			continue
		}
		a, ok := parseAppointment(r.State, now.Location())
		if !ok || a.allDay || !a.busy || a.start.Before(c.cursor.Started) || a.start.After(now.Add(48*time.Hour)) || a.end.Sub(a.start) < 15*time.Minute {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO released_windows(route,principal,revision,resource,starts,ends) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, c.source.ID, c.principal, c.source.Revision, r.ID, a.start, a.end); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) opening(ctx context.Context, tx pgx.Tx, now time.Time, main string) (Opportunity, error) {
	var start, end time.Time
	var key, account string
	err := tx.QueryRow(ctx, `SELECT w.starts,w.ends,w.route||w.principal||w.resource,c.display_label
 FROM released_windows w JOIN mcp_polls p USING(route,principal,revision)
 JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
 WHERE w.starts<$1 AND w.ends>=$2 AND attention_allowed(mcp_area(w.route,w.principal),$3::text::timestamp,false)
 AND NOT EXISTS(SELECT FROM notification_preferences n WHERE n.connector=c.id AND n.account=c.account AND n.subject=w.resource AND n.choice='mute')
 ORDER BY w.starts,w.route,w.resource LIMIT 1`, nextDayStart(now), now.Add(15*time.Minute), wall(now)).Scan(&start, &end, &key, &account)
	if errors.Is(err, pgx.ErrNoRows) {
		return Opportunity{}, nil
	}
	if err != nil {
		return Opportunity{}, err
	}
	from := start.In(now.Location())
	if now.After(from) {
		from = now
	}
	focus, err := s.focusUntil(ctx, tx, from, end)
	if err != nil || focus == nil || focus.Window == "" {
		return Opportunity{}, err
	}
	if focus.topic != "" {
		main = focus.topic
	}
	return suggestion("opening", main, signature(key, start.UTC().String(), end.UTC().String(), focus.identity), "Time opened up", focus.Title, focus.Window+" · "+focus.Reason, "Calendar · "+account, "Recheck availability and prepare a first step for this opening."), nil
}
func suggestion(kind, topic, key, title, detail, reason, source, draft string) Opportunity {
	id := signature("daily", kind, topic, key)
	rev := signature(id, title, detail, source)
	n, _ := strconv.ParseInt(rev[:12], 16, 64)
	return Opportunity{ID: fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:32]), Topic: topic, Kind: kind, Title: title, Detail: detail, Evidence: reason, Source: source, Basis: draft, Rev: n + 1, key: rev}
}

func (s *Store) candidates(ctx context.Context, tx pgx.Tx, now time.Time) ([]Opportunity, *Opportunity, error) {
	var main, mode string
	var paused bool
	err := tx.QueryRow(ctx, "SELECT id::text,initiative,paused FROM topics CROSS JOIN chat_automation WHERE is_chat").Scan(&main, &mode, &paused)
	if err != nil || paused || mode == "Quiet" || s.schedule.quiet(now) {
		return nil, nil, err
	}
	var candidates []Opportunity
	add := func(v Opportunity, err error) error {
		if err == nil && v.ID != "" {
			candidates = append(candidates, v)
		}
		return err
	}
	if err = add(s.opening(ctx, tx, now, main)); err != nil {
		return nil, nil, err
	}
	if err = add(nextMeeting(ctx, tx, now, main)); err != nil {
		return nil, nil, err
	}
	if err = add(requestIdea(ctx, tx, now)); err != nil {
		return nil, nil, err
	}
	if err = add(replyIdea(ctx, tx, now)); err != nil {
		return nil, nil, err
	}
	awaited, err := awaitedReplies(ctx, tx, now, main)
	if err != nil {
		return nil, nil, err
	}
	candidates = append(candidates, awaited...)
	if err = add(parallelWork(ctx, tx, now)); err != nil {
		return nil, nil, err
	}
	if mode == "Proactive" {
		if err = add(documentConflict(ctx, tx, now)); err != nil {
			return nil, nil, err
		}
	}
	blocks, err := focusCandidates(ctx, tx, now, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, b := range blocks {
		detail := fmt.Sprintf("%d min · %s", b.Minutes, b.Basis)
		if b.Deadline != nil {
			detail += " · due " + b.Deadline.In(now.Location()).Format(time.RFC3339)
		}
		candidates = append(candidates, suggestion("task", b.Topic, b.ID, b.Title, detail, detail, "Task", "Review this task and prepare the next step."))
		candidates[len(candidates)-1].option = b.ID
		candidates[len(candidates)-1].urgent = b.Deadline != nil && b.Deadline.Before(nextDayStart(now))
	}
	var visible []Opportunity
	var undo *Opportunity
	var latest time.Time
	if len(candidates) == 0 {
		return nil, nil, nil
	}
	var dismissals map[string]time.Time
	var counts map[string]int
	if err := tx.QueryRow(ctx, `SELECT (SELECT jsonb_object_agg(fingerprint,dismissed_at) FROM opportunity_dismissals WHERE fingerprint=ANY($1)),
 (SELECT jsonb_object_agg(category,n) FROM (SELECT category,count(*) n FROM opportunity_dismissals WHERE dismissed_at>$2::timestamptz-interval '7 days' GROUP BY category) recent)`, candidateKeys(candidates), now).Scan(&dismissals, &counts); err != nil {
		return nil, nil, err
	}
	for _, v := range candidates {
		if at, ok := dismissals[v.key]; ok {
			if at.After(latest) && now.Sub(at) < 24*time.Hour {
				latest = at
				undo = &v
			}
			continue
		}
		v.dismissed = counts[v.Kind]
		visible = append(visible, v)
	}
	return visible, undo, nil
}
func candidateKeys(rows []Opportunity) []string {
	keys := make([]string, len(rows))
	for i, v := range rows {
		keys[i] = v.key
	}
	return keys
}
func (s *Store) suggestionFeedback(ctx context.Context, tx pgx.Tx, c WorkChange) error {
	if c.fromProposal || c.Title != "" || c.Answer != "" || c.Restore != 0 || c.At != "" || c.Cooldown != "" || c.Target == "" || c.Rev < 1 {
		return ErrWorkInvalid
	}
	now := s.schedule.now().In(s.schedule.zone)
	options, undo, err := s.suggestions(ctx, tx, now)
	if err != nil {
		return err
	}
	if c.Status == "undo" {
		if undo == nil || undo.ID != c.Target || undo.Rev != c.Rev {
			return ErrWorkChanged
		}
		_, err = tx.Exec(ctx, "DELETE FROM opportunity_dismissals WHERE source_id=$1 AND fingerprint=$2", c.Target, undo.key)
		return err
	}
	if c.Status != "dismiss" {
		return ErrWorkInvalid
	}
	for _, v := range options {
		if v.ID != c.Target || v.Rev != c.Rev {
			continue
		}
		_, err = tx.Exec(ctx, `INSERT INTO opportunity_dismissals(source_id,fingerprint,category,dismissed_at,topic_id,feedback_seq) VALUES($1,$2,$3,$4,$5,(SELECT head+1 FROM sync_clock))
 ON CONFLICT(source_id) DO UPDATE SET fingerprint=excluded.fingerprint,category=excluded.category,dismissed_at=excluded.dismissed_at,topic_id=excluded.topic_id,feedback_seq=excluded.feedback_seq`, v.ID, v.key, v.Kind, now, v.Topic)
		return err
	}
	return ErrWorkChanged
}

func replyIdea(ctx context.Context, tx pgx.Tx, now time.Time) (Opportunity, error) {
	var id, topic, title, project, next string
	var due time.Time
	err := tx.QueryRow(ctx, `SELECT c.id::text,t.id::text,c.title,CASE WHEN t.is_chat THEN 'Main Chat' ELSE t.name END,c.next_step,c.due_at
 FROM chat_commitments c JOIN topics t ON t.id=c.topic_id
 WHERE c.waiting_on='owner' AND c.state IN ('waiting','due') AND c.write_id IS NULL AND c.blocker='' AND NOT c.check_only
 AND c.due_at BETWEEN $1::timestamptz-interval '3 days' AND $1::timestamptz+interval '24 hours'
 AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible) AND attention_allowed(topic_area(t.id),$2::text::timestamp,false)
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=c.id AND sn.resume_at>$1)
 ORDER BY c.due_at,c.id LIMIT 1`, now, wall(now)).Scan(&id, &topic, &title, &project, &next, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return Opportunity{}, nil
	}
	if err != nil {
		return Opportunity{}, err
	}
	reason := "Your commitment is still open · Due " + due.In(now.Location()).Format("Mon, Jan 2 at 15:04")
	if next != "" {
		reason += " · " + next
	}
	offer := suggestion("followup", topic, id+due.String(), "Does someone need an update?", title, reason, "Commitments · "+project, "Check whether this was already handled. If someone is still waiting, draft a short update.")
	offer.urgent = due.Before(nextDayStart(now))
	return offer, nil
}

func parallelWork(ctx context.Context, tx pgx.Tx, now time.Time) (Opportunity, error) {
	var cluster, topic, ref, one, two, a, b string
	err := tx.QueryRow(ctx, `WITH reports AS MATERIALIZED (
 SELECT n.cluster,n.ref,r.topic_id,r.observed,r.event_id,r.summary,r.phase,r.connector,e.resource_id,
 concat_ws(' · ',split_part(r.connector,'_',1),nullif(r.display_label,''),CASE WHEN e.resource_id LIKE 'slack:%' THEN split_part(e.resource_id,':',2) END) AS origin
 FROM visible_reports r JOIN known_nodes n ON n.id=r.issue JOIN connector_events e ON e.id=r.event_id
 WHERE NOT r.duplicate AND r.observed>$1::timestamptz-interval '5 days' AND attention_allowed(topic_area(r.topic_id),$2::text::timestamp,false)
 AND attention_allowed(e.notice_area,$2::text::timestamp,false)
 ORDER BY r.observed DESC LIMIT 100)
 SELECT x.cluster::text,x.topic_id::text,x.ref,x.origin,y.origin,x.summary,y.summary
 FROM reports x JOIN reports y ON x.cluster=y.cluster AND x.topic_id=y.topic_id
 AND (x.observed,x.event_id)>(y.observed,y.event_id) AND (x.connector<>y.connector OR x.resource_id LIKE 'slack:%' AND y.resource_id LIKE 'slack:%' AND x.resource_id<>y.resource_id)
 WHERE x.phase NOT IN ('resolved','verified','deployed','merged') AND x.summary<>y.summary
 AND NOT EXISTS(SELECT FROM reports z WHERE z.cluster=x.cluster AND (z.observed,z.event_id)>(x.observed,x.event_id))
 ORDER BY x.observed DESC,y.observed DESC LIMIT 1`, now, wall(now)).Scan(&cluster, &topic, &ref, &one, &two, &a, &b)
	if errors.Is(err, pgx.ErrNoRows) {
		return Opportunity{}, nil
	}
	if err != nil {
		return Opportunity{}, err
	}
	return suggestion("overlap", topic, cluster, "Compare updates on "+ref, one+" · "+shortText(a, 150), two+" · "+shortText(b, 150), "Activity · "+ref, "Check whether these discussions overlap. Summarize differences and suggest how to coordinate."), nil
}
func shortText(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

func nextMeeting(ctx context.Context, tx pgx.Tx, now time.Time, main string) (Opportunity, error) {
	var resources []connector.Resource
	err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(observation ORDER BY resource),'[]') FROM `+calendarResources+`
 WHERE observation->'meeting'->>'series'<>'' AND attention_allowed(account_area,$1::text::timestamp,false)`, wall(now)).Scan(&resources)
	if err != nil {
		return Opportunity{}, err
	}
	for _, m := range meetings("", resources, now) {
		if m.start.After(now.Add(24 * time.Hour)) {
			break
		}
		b := newBrief("Prepare", now)
		if err = b.continueSeries(ctx, tx, main, &m, now); err != nil {
			return Opportunity{}, err
		}
		if len(b.Sections) == 0 {
			continue
		}
		var evidence []string
		for _, section := range b.Sections {
			if len(section.Items) == 0 {
				continue
			}
			label, _, _ := strings.Cut(section.Title, " · ")
			evidence = append(evidence, label+" · "+shortText(section.Items[0].Text, 160))
		}
		return suggestion("meeting", main, m.slot, "Prepare for "+m.title, strings.Join(evidence, "\n"), "Next meeting · "+m.start.In(now.Location()).Format("Mon, Jan 2 at 15:04"), b.Sections[0].Title, "Prepare a short agenda from the last recap. Check current commitments, flag changes and draft talking points."), nil
	}
	return Opportunity{}, nil
}

func requestIdea(ctx context.Context, tx pgx.Tx, now time.Time) (Opportunity, error) {
	var id, topic, summary, source string
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT r.event_id::text,r.topic_id::text,r.summary,concat_ws(' · ',CASE WHEN e.resource_id LIKE 'slack:%' THEN 'Slack' ELSE 'Gmail' END,nullif(r.display_label,'')),r.observed
 FROM visible_reports r JOIN matter_reports facts USING(event_id) JOIN connector_events e ON e.id=r.event_id
 JOIN messages m ON m.id=r.message_id AND m.erased_at IS NULL
 WHERE facts.requests_reply AND NOT r.duplicate AND e.state='delivered'
 AND r.observed BETWEEN $1::timestamptz-interval '48 hours' AND $1::timestamptz-interval '2 hours'
 AND attention_allowed(topic_area(r.topic_id),$2::text::timestamp,false) AND attention_allowed(e.notice_area,$2::text::timestamp,false)
 AND NOT EXISTS(SELECT FROM delivery_feedback f WHERE f.event_id=e.id AND rating<>'helpful')
 AND NOT EXISTS(SELECT FROM messages reply WHERE reply.reply_to=m.id AND reply.author='owner' AND reply.erased_at IS NULL)
 AND NOT EXISTS(SELECT FROM visible_reports later WHERE later.person=r.person AND later.observed>r.observed AND later.topic_id=r.topic_id)
 ORDER BY r.observed DESC LIMIT 1`, now, wall(now)).Scan(&id, &topic, &summary, &source, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return Opportunity{}, nil
	}
	if err != nil {
		return Opportunity{}, err
	}
	return suggestion("reply", topic, id, "Still need to reply?", summary, "An earlier message asked for a response. Replies outside Waddleby may be missing.", source+" · "+at.In(now.Location()).Format("Mon 15:04"), "Check the latest thread first. If the question is still open, draft a reply for review."), nil
}
