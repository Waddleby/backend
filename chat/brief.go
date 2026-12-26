package chat

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/connector"
)

func holdForBrief(ctx context.Context, tx pgx.Tx, id, kind, topic, body string, release *time.Time) error {
	_, err := tx.Exec(ctx, "INSERT INTO brief_items(source_id,kind,topic_id,body,release_at,area) VALUES($1,$2,$3,$4,$5,topic_area($3))", id, kind, topic, body, release)
	return err
}

func queueAlert(ctx context.Context, tx pgx.Tx, id, kind string) error {
	_, err := tx.Exec(ctx, "INSERT INTO chat_push(message_id,device_id,kind) SELECT $1,id,$2 FROM push_devices ON CONFLICT DO NOTHING", id, kind)
	return err
}

// Calendar facts stay internal. Only the resulting action goes to clients.
type calendarFacts struct {
	allDay, canPrepare, conflict bool
}

type briefItem struct {
	calendar                              calendarFacts
	meeting                               *meetingPlan
	promises                              []pendingPromise
	taskRev                               int64
	taskTitle                             string
	review                                *reviewDraft
	id, kind, topic, body, stale, related string
	link                                  string
	important                             bool
	turn                                  *string
	main, active, pending, draft          bool
}

// An all-day block can explain a constraint in a brief, but does not
// warrant a notification or a planning job on its own.
func hasBriefItems(plan []briefItem) bool {
	return slices.ContainsFunc(plan, func(item briefItem) bool { return !item.calendar.allDay })
}

// Recheck the policy at publication. Reading and draining the inbox under
// the sync clock makes concurrent workers and restarts safe. No AI slot is
// needed, even when overnight checks exhausted today's allowance.
func (s *Store) morningBrief(ctx context.Context, now time.Time) error {
	if s.schedule.quiet(now) {
		return nil
	}
	local := now.In(s.schedule.zone)
	rows, err := s.db.Query(ctx, `SELECT DISTINCT area FROM brief_items b WHERE area<>'' AND (release_at IS NULL OR release_at<=$1)
 AND brief_allowed(b,$2::text::timestamp)`, now, wall(local))
	if err != nil {
		return err
	}
	groups, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, area := range groups {
		if err = s.releaseBrief(ctx, now, "", area); err != nil {
			return err
		}
	}
	return s.releaseBrief(ctx, now, s.schedule.briefDay(now), "")
}

func (s *Store) releaseBrief(ctx context.Context, now time.Time, day, area string) error {
	local := wall(now.In(s.schedule.zone))
	var ready bool
	if err := s.db.QueryRow(ctx, `SELECT NOT paused AND (EXISTS(SELECT FROM brief_items b WHERE b.area=$3 AND brief_allowed(b,$4::text::timestamp) AND (release_at IS NULL OR release_at<=$1) AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=b.source_id AND sn.resume_at>$1)) OR ($2::text<>'' AND coalesce(last_brief::text,'')<$2 AND NOT EXISTS(SELECT FROM brief_plans WHERE morning))) FROM chat_automation`, now, day, area, local).Scan(&ready); err != nil || !ready {
		return err
	}
	return s.connectorChange(ctx, func(tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, `SELECT b.source_id::text,b.kind,b.topic_id::text,b.body,r.turn_id::text,t.is_chat,t.state='active' AND (b.kind<>'schedule' OR (NOT sc.cancelled AND (sc.kind='reminder' OR r.limits_rev=t.limits_rev) AND `+currentMonitorAlert+` AND NOT EXISTS(SELECT FROM plan_readiness p WHERE p.schedule_id=sc.id AND (`+staleStep+` OR (SELECT initiative='Quiet' FROM chat_automation))) AND (sc.expires_at IS NULL OR sc.expires_at>now()))),
 EXISTS(SELECT FROM approval_status WHERE request_id=b.source_id AND reason='' AND w.state='pending')
 OR EXISTS(SELECT FROM chat_requests r WHERE r.id=b.source_id AND r.state='pending' AND r.proposal->>'tool'='booking_draft' AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>'')),w.request_id IS NULL,coalesce(v.reason,''),b.draft,b.promises,b.important,coalesce(e.connector,''),coalesce(e.resource_id,''),coalesce(ea.address,''),coalesce(e.link,'')
 FROM brief_items b JOIN topics t ON t.id=b.topic_id
 LEFT JOIN connector_events e ON e.id=b.source_id AND b.kind='event'
 LEFT JOIN connector_accounts ea ON ea.id=e.connector AND ea.account=e.account
 LEFT JOIN chat_schedule_runs r ON r.id=b.source_id AND b.kind='schedule'
 LEFT JOIN chat_schedules sc ON sc.id=r.schedule_id
 LEFT JOIN wake_status v ON v.id=b.source_id AND b.kind='event'
 LEFT JOIN connector_writes w ON w.request_id=b.source_id AND b.kind='approval'
 WHERE b.area=$2 AND brief_allowed(b,$3::text::timestamp) AND NOT (SELECT paused FROM chat_automation) AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=b.source_id AND sn.resume_at>$1) AND (release_at IS NULL OR release_at<=$1)
 ORDER BY b.saved_at,b.source_id LIMIT 100`, now, area, local)
		if err != nil {
			return false, err
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
			var b briefItem
			var source, resource, address, stored string
			err := row.Scan(&b.id, &b.kind, &b.topic, &b.body, &b.turn, &b.main, &b.active, &b.pending, &b.draft, &b.stale, &b.review, &b.promises, &b.important, &source, &resource, &address, &stored)
			b.link = eventLink(source, resource, address, stored)
			if b.stale != "" {
				b.active = false
			}
			return b, err
		})
		if err != nil {
			return false, err
		}
		// Recheck pending input under the same lock as delivery. A later
		// correction may have resolved the item while it was waiting.
		keep := items[:0]
		for _, item := range items {
			if item.kind == "event" && item.active {
				var discretionary bool
				if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM connector_events WHERE id=$1 AND reason='conversation_busy')", item.id).Scan(&discretionary); err != nil {
					return false, err
				}
				if discretionary {
					busy, err := conversationBusy(ctx, tx, item.topic)
					if err != nil {
						return false, err
					}
					if busy {
						if _, err = tx.Exec(ctx, "UPDATE brief_items SET release_at=$2 WHERE source_id=$1", item.id, now.Add(5*time.Minute)); err != nil {
							return false, err
						}
						continue
					}
				}
			}
			keep = append(keep, item)
		}
		items = keep
		for i, item := range items {
			if item.kind != "schedule" || item.turn == nil || !item.active {
				continue
			}
			var id string
			if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT s.id::text FROM chat_schedules s JOIN chat_schedule_runs r ON r.schedule_id=s.id WHERE s.project_review AND r.turn_id=$1),'')`, *item.turn).Scan(&id); err != nil {
				return false, err
			}
			if id != "" {
				facts, err := currentReview(ctx, tx, item.topic, id)
				if err != nil {
					return false, err
				}
				for _, fact := range facts {
					if fact.selected {
						items[i].related = fact.Related
					}
				}
				if len(facts) == 0 {
					items[i].active = false
					items[i].stale = "superseded"
				}
			}
		}
		plan, err := agenda(ctx, tx, day, now.In(s.schedule.zone))
		if err != nil || len(items) == 0 && !hasBriefItems(plan) {
			return false, err
		}
		// Stale held entries still need cleanup below, but cannot justify delivery.
		if !hasBriefItems(plan) && !slices.ContainsFunc(items, func(v briefItem) bool {
			return v.active && (v.kind != "approval" || v.pending)
		}) {
			plan = nil
		}
		var main string
		if err = tx.QueryRow(ctx, "SELECT id::text FROM topics WHERE is_chat").Scan(&main); err != nil {
			return false, err
		}
		id := newID()
		title := "Morning brief"
		if area != "" {
			if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(areas->$1::text->>'digest',''),'Updates') FROM attention_settings`, area).Scan(&title); err != nil {
				return false, err
			}
		}
		brief := newBrief(title, now.In(s.schedule.zone))
		if area == "work" {
			mode, e := dayMode(ctx, tx, now.In(s.schedule.zone))
			if e != nil {
				return false, e
			}
			if mode == "returning" {
				brief.Title = "Back at work"
			}
		}
		if area != "" {
			brief.Area = area
		}
		topics := map[string]bool{}
		var pending, drafts, updates int
		var approvals []string

		included := map[string]bool{}
		var scheduled, commitments []string
		var pendingPromises []briefItem
		var sources []briefItem
		if len(plan) > 0 || day != "" && len(items) > 0 {
			intro := ""
			curated := false
			if day != "" && area == "" {
				var e error
				plan, intro, curated, e = s.dailySelection(ctx, tx, "morning", now.In(s.schedule.zone), plan, items)
				if e != nil {
					return false, e
				}
			}
			brief.note("Overview", intro)
			if area == "" && day != "" && !curated && len(plan) > 0 {
				ideas, _, err := s.suggestions(ctx, tx, now.In(s.schedule.zone))
				if err != nil {
					return false, err
				}
				for _, v := range ideas {
					if v.Topic == main && v.Kind != "followup" {
						brief.note("Suggested next step", v.Title+" · "+v.Detail+" · "+v.Evidence+" · "+v.Source)
						break
					}
				}
			}
			brief.agenda(plan, []string{"decisions", "calendar", "reminders", "deadlines", "completed"}, false)
			picked := false
			for _, entry := range plan {
				if entry.kind == "task" {
					if picked && !curated {
						continue
					}
					picked = true
					brief.add("Suggested next step", entry)
				}
				if entry.topic != "" && entry.topic != main {
					topics[entry.topic] = true
				}
				sources = append(sources, entry)
			}
		}
		size := len(brief.text())
		for _, b := range items {
			if b.main && len(brief.Sections) > 0 && size+len(b.body) > 28<<10 {
				break
			}
			if _, err = tx.Exec(ctx, "DELETE FROM brief_items WHERE source_id=$1", b.id); err != nil {
				return false, err
			}
			if b.active && (b.kind != "approval" || b.pending) {
				if _, err = tx.Exec(ctx, `UPDATE notice_decisions SET released_at=now(),message_id=$2 WHERE source_id=$1`, b.id, id); err != nil {
					return false, err
				}
			} else {
				if _, err = tx.Exec(ctx, `UPDATE notice_decisions SET outcome='withdrawn', reason=coalesce(nullif($2,''),'superseded')
					WHERE source_id=$1 AND released_at IS NULL`, b.id, b.stale); err != nil {
					return false, err
				}
			}
			if b.kind == "approval" {
				if b.pending && b.active {
					sources = append(sources, b)
					approvals = append(approvals, b.id)
					if b.draft {
						drafts++
					} else {
						pending++
					}
					if !b.main {
						topics[b.topic] = true
					}
				}
				continue
			}
			var message *string
			outcome := "silent"
			if b.active {
				sources = append(sources, b)
				if len(b.promises) > 0 && b.main && b.review == nil {
					pendingPromises = append(pendingPromises, b)
				}
				outcome = "delivered"
				if b.main && b.review == nil {
					// Keep every source receipt while coalescing identical overnight updates.
					text := strings.TrimSpace(b.body)
					if !included[text] || b.kind == "schedule" {
						brief.note("Since your last brief", withLink(text, b.link))
						size += len(text) + len(b.link) + 7
						included[text] = true
					}
					if b.kind == "schedule" {
						scheduled = append(scheduled, b.id)
						continue
					}
				} else {
					// Research and conversation context stay in their original topic.
					target := newID()
					if _, err = appendMessage(ctx, tx, b.topic, target, withLink(b.body, b.link), nil, b.turn); err != nil {
						return false, err
					}
					if b.related != "" && b.related != b.topic {
						if err = linkTopic(ctx, tx, target, b.related); err != nil {
							return false, err
						}
					}
					if b.kind == "schedule" && b.turn != nil {
						if err = completePlan(ctx, tx, b.id, target); err != nil {
							return false, err
						}
						if err = saveResearch(ctx, tx, *b.turn, target, b.body); err != nil {
							return false, err
						}
					}
					message = &target
					if err = savePromises(ctx, tx, b.topic, target, b.promiseEvent(), b.promises); err != nil {
						return false, err
					}
					if b.review != nil {
						staged, err := b.review.stage(ctx, tx, b.topic, target, reviewInBrief)
						if err != nil {
							return false, err
						}
						if staged {
							var request string
							if err := tx.QueryRow(ctx, "SELECT id::text FROM chat_requests WHERE message_id=$1 AND state='pending'", target).Scan(&request); err != nil {
								return false, err
							}
							approvals = append(approvals, request)
							pending++
						} else if b.main {
							brief.note("Since your last brief", withLink(strings.TrimSpace(b.body), b.link))
							size += len(b.body) + 6
						}
					}
					if !b.main {
						topics[b.topic] = true
						if area != "" && b.kind == "event" && b.review == nil {
							brief.note("Updates", withLink(strings.SplitN(b.body, "\n\n", 2)[0], b.link))
						} else {
							updates++
						}
					}
				}
			}
			if b.kind == "schedule" {
				_, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET outcome=$2,message_id=$3 WHERE id=$1", b.id, outcome, message)
			} else if b.kind == "connection" {
				continue
			} else if b.kind == "commitment" {
				if b.active && b.main {
					commitments = append(commitments, b.id)
				} else if b.active {
					_, err = tx.Exec(ctx, "UPDATE chat_commitments SET notice_id=$2 WHERE id=$1 AND state='due'", b.id, message)
				}
			} else {
				_, err = tx.Exec(ctx, `UPDATE connector_events SET state=$2,reason=coalesce(nullif($3,''),reason),message_id=coalesce($4,message_id) WHERE id=$1`, b.id, outcome, b.stale, message)
			}
			if err != nil {
				return false, err
			}
		}
		// Keep a readable summary for copy and notifications, and link live requests
		// directly from the new presentation without exposing a draft in Main.
		if len(approvals) > 0 {
			rows, err := tx.Query(ctx, `SELECT r.id::text,r.topic_id::text,'decision',CASE WHEN t.is_chat THEN '' ELSE t.name||' · ' END||`+decisionLabel+`
 FROM chat_requests r JOIN topics t ON t.id=r.topic_id WHERE r.id=ANY($1::uuid[]) AND r.state='pending' ORDER BY r.created_at,r.id`, approvals)
			if err != nil {
				return false, err
			}
			actions, err := collectBriefItems(rows)
			if err != nil {
				return false, err
			}
			for _, item := range actions {
				brief.add("Ready for review", item)
			}
		}
		brief.counts(updates, drafts, pending)
		if area == "" && day != "" {
			if err := brief.noteGap(ctx, tx, now.In(s.schedule.zone), false); err != nil {
				return false, err
			}
			brief.morningActions()
		}
		if len(brief.Sections) == 0 {
			return true, nil
		}
		if _, err = appendMessage(ctx, tx, main, id, brief.text(), nil, nil); err != nil {
			return false, err
		}
		for _, b := range pendingPromises {
			if err = savePromises(ctx, tx, b.topic, id, b.promiseEvent(), b.promises); err != nil {
				return false, err
			}
		}
		if len(commitments) > 0 {
			if _, err = tx.Exec(ctx, "UPDATE chat_commitments SET notice_id=$1 WHERE id=ANY($2::uuid[]) AND state='due'", id, commitments); err != nil {
				return false, err
			}
		}
		if len(scheduled) > 0 {
			if _, err = tx.Exec(ctx, "UPDATE chat_schedule_runs SET outcome='delivered',message_id=$1 WHERE id=ANY($2::uuid[])", id, scheduled); err != nil {
				return false, err
			}
		}
		for topic := range topics {
			if err = linkTopic(ctx, tx, id, topic); err != nil {
				return false, err
			}
		}
		for _, b := range sources {
			if b.kind == "calendar" {
				continue
			}
			if b.kind == "deadline" {
				b.kind = "task"
			}
			if _, err = tx.Exec(ctx, "INSERT INTO brief_sources VALUES($1,$2,$3)", id, b.id, b.kind); err != nil {
				return false, err
			}
		}
		period := "morning"
		if area != "" {
			period = "custom"
		}
		return true, publishBrief(ctx, tx, id, period, brief)
	})
}

// One daily planning section even on a quiet night. If the worker starts
// late, avoid sending a surprise evening digest of open tasks.
func (p SchedulePolicy) briefDay(now time.Time) string {
	local := now.In(p.zone)
	minute := local.Hour()*60 + local.Minute()
	start := p.morningMinute()
	if minute < start || minute >= start+180 || p.quiet(now) {
		return ""
	}
	return local.Format(time.DateOnly)
}

func agenda(ctx context.Context, tx pgx.Tx, day string, now time.Time) ([]briefItem, error) {
	if day == "" {
		return nil, nil
	}
	tag, err := tx.Exec(ctx, "UPDATE chat_automation SET last_brief=$1::text::date WHERE NOT paused AND (last_brief IS NULL OR last_brief<$1::text::date) AND NOT EXISTS(SELECT FROM brief_plans WHERE morning)", day)
	if err != nil || tag.RowsAffected() == 0 {
		return nil, err
	}
	return agendaAt(ctx, tx, now)
}

// A check-back is eligible while waiting on either person. The delivery
// decision rechecks this after the brief is queued.
const waitingObligation = `state='waiting' AND waiting_on IN ('owner','other') AND write_id IS NULL`

// Remind about an owner obligation before it falls due. Never report
// the agent's own polling deadline as something the owner must do.
const ownerDeadlines = `SELECT id,topic_id,'obligation' AS kind,due_at AS stamp,
 CASE WHEN waiting_on='other' OR check_only THEN 'Check back · ' ELSE 'Due · ' END||title||
 CASE WHEN blocker='' THEN '' ELSE ' · '||blocker END||
 CASE WHEN next_step='' THEN '' ELSE ' · '||next_step END AS label
 FROM chat_commitments CROSS JOIN period WHERE ` + waitingObligation + `
 AND due_at>=period.starts AND due_at<period.ends`

// Pick a single role for a task in each digest. The same task can be
// ready and due today, but a brief has one link per source ID.
const agendaTasks = `SELECT task.id,task.topic_id,
 CASE WHEN due THEN 'deadline' ELSE 'task' END AS kind,
 CASE WHEN due THEN p.deadline ELSE task.updated_at END AS stamp,
 CASE WHEN due THEN 'Deadline · '||task.title
 WHEN task.state='failed' THEN 'Review failed task · '||task.title
 WHEN p.deadline<=period.starts THEN 'Review overdue task · '||task.title
 WHEN p.schedule_id IS NOT NULL THEN 'Review plan · '||task.title
 WHEN topic.blocker<>'' THEN 'Resolve · '||topic.blocker
 WHEN topic.next_step<>'' THEN topic.next_step ELSE task.title END AS label
 FROM chat_tasks task JOIN topics topic ON topic.id=task.topic_id
 LEFT JOIN plan_readiness p ON p.task_id=task.id
 CROSS JOIN period
 CROSS JOIN LATERAL (SELECT p.deadline>=period.starts AND p.deadline<period.ends AND task.state='open' AS due) d
 WHERE task.state IN ('open','failed') AND task.codex_visible AND (topic.is_chat OR topic.codex_visible)
 AND (p.task_id IS NULL OR due OR p.deadline<=period.starts OR (p.ready AND p.mode='manual')
 OR p.schedule_id IS NOT NULL AND NOT EXISTS(
   SELECT FROM chat_schedules s WHERE s.id=p.schedule_id AND (s.due_at IS NOT NULL
   OR EXISTS(SELECT FROM chat_schedule_runs r WHERE r.schedule_id=s.id AND r.outcome IN ('running','deferred')))))`

func agendaAt(ctx context.Context, tx pgx.Tx, now time.Time) ([]briefItem, error) {
	return agendaFor(ctx, tx, now, now, "", "", false, true)
}

func agendaFor(ctx context.Context, tx pgx.Tx, now, observed time.Time, topic, area string, named, calendarEnabled bool) ([]briefItem, error) {
	tomorrow := nextDayStart(now)
	rows, err := tx.Query(ctx, `WITH period AS (SELECT $1::timestamptz AS starts,$2::timestamptz AS ends), candidates AS (
 SELECT r.id,r.topic_id,'decision' AS kind,r.created_at AS stamp,`+decisionLabel+` AS label
 FROM chat_requests r WHERE state='pending' AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id) AND NOT EXISTS(SELECT FROM approval_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM brief_items WHERE source_id=r.id)
 UNION ALL `+ownerDeadlines+`
 UNION ALL `+agendaTasks+`
 UNION ALL SELECT id,topic_id,'progress',updated_at,title FROM chat_tasks WHERE state='done' AND codex_visible AND updated_at>=$3
 UNION ALL SELECT id,topic_id,'upcoming',due_at,detail FROM chat_schedules WHERE due_at>$1 AND due_at<$2 AND NOT cancelled AND kind NOT IN ('research','monitor') AND NOT document_update AND NOT project_review
 ), ranked AS (
 SELECT c.id,c.topic_id,c.kind,c.stamp,CASE WHEN o.preference='first' THEN 'First · '||k.title ELSE c.label END AS label,t.is_chat,t.name,
 CASE WHEN k.state='open' AND coalesce(pr.ready,true) AND pr.schedule_id IS NULL AND coalesce(pr.mode,'manual')='manual' AND t.blocker='' THEN k.rev ELSE 0 END AS prepare_rev,
 coalesce(k.title,'') AS prepare_title,row_number() OVER(PARTITION BY c.kind ORDER BY
 CASE WHEN c.kind='task' AND o.preference='first' THEN o.position ELSE 0 END DESC,
 CASE WHEN kind IN ('upcoming','deadline','obligation') THEN stamp END, CASE WHEN kind='task' THEN t.is_chat END DESC,t.pinned DESC,stamp DESC,c.id) pos
 FROM candidates c JOIN topics t ON t.id=c.topic_id
 LEFT JOIN chat_tasks k ON c.kind='task' AND k.id=c.id
 LEFT JOIN plan_readiness pr ON pr.task_id=k.id
 LEFT JOIN day_order o ON o.task_id=k.id AND o.task_rev=k.rev AND o.day=$4::text::date
 WHERE ($5='' OR t.id::text=$5) AND ($8='' OR t.context_state='confirmed' AND t.context_area=$8) AND attention_allowed(topic_area(t.id),$9::text::timestamp,false) AND coalesce(o.preference,'normal')<>'later'
 AND NOT EXISTS(SELECT FROM snoozed_attention sn WHERE sn.target=c.id AND sn.resume_at>$7
   AND sn.kind=CASE c.kind WHEN 'obligation' THEN 'commitment' WHEN 'deadline' THEN 'task' ELSE c.kind END)
 AND ($6 OR c.kind<>'progress' OR NOT EXISTS(SELECT FROM brief_sources b JOIN messages m ON m.id=b.message_id
  WHERE b.source_id=c.id AND b.kind='progress' AND m.created_at>=c.stamp AND NOT EXISTS(SELECT FROM chat_briefs cb WHERE cb.message_id=b.message_id AND cb.period='custom')))
 AND t.state='active' AND (t.is_chat OR (t.in_workspace AND t.codex_visible))
 )
 SELECT id::text,topic_id::text,kind,stamp,CASE WHEN is_chat THEN label ELSE name||' · '||label END,prepare_rev,prepare_title
 FROM ranked WHERE pos<=CASE kind WHEN 'decision' THEN 5 WHEN 'upcoming' THEN 5 ELSE 3 END ORDER BY CASE WHEN kind IN ('upcoming','deadline','obligation') THEN stamp END,kind,pos`, now, tomorrow, observed.AddDate(0, 0, -1), now.Format(time.DateOnly), topic, named, observed, area, wall(observed))
	if err != nil {
		return nil, err
	}
	plan, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
		var b briefItem
		var stamp time.Time
		err := row.Scan(&b.id, &b.topic, &b.kind, &stamp, &b.body, &b.taskRev, &b.taskTitle)
		if b.kind == "upcoming" || b.kind == "deadline" || b.kind == "obligation" {
			b.body = stamp.In(now.Location()).Format("15:04") + "  " + b.body
		}
		return b, err
	})
	if err != nil {
		return nil, err
	}
	if !calendarEnabled || topic != "" {
		return plan, nil
	}
	calendar, err := areaCalendar(ctx, tx, now, tomorrow, area)
	return append(plan, calendar...), err
}

// Describe the decision without copying a draft or an address into Main Chat.
const decisionLabel = `CASE r.proposal->>'tool'
 WHEN 'ask_feedback' THEN 'Answer a question'
 WHEN 'booking_draft' THEN 'Review a booking conflict'
 WHEN 'connector_write' THEN CASE r.proposal->>'operation'
  WHEN 'create_email' THEN 'Review an email'
  WHEN 'create_event' THEN 'Review a calendar event'
  WHEN 'create_comment' THEN 'Review a comment'
  ELSE 'Review a device change' END
 ELSE 'Review a permission request' END`

// Use the current primary calendar only. Never wake inference for the agenda.
func calendarAgenda(ctx context.Context, tx pgx.Tx, from, until time.Time) ([]briefItem, error) {
	return areaCalendar(ctx, tx, from, until, "")
}

// A successful poll applies only to the exact grant it scanned. Include
// missing or stale snapshots in the coverage check, never as empty days.
const calendarAccounts = `(SELECT a.id,a.account,a.resources,jsonb_build_object('area',mcp_area(p.route,p.principal)) AS owner_context,a.display_label,
 coalesce(p.last_success IS NOT NULL AND p.failures=0 AND p.reason<>'catch_up'
 AND p.next_check>now()-interval '2 minutes' AND p.last_success>now()-interval '32 minutes'
 AND a.id IS NOT NULL AND NOT (a.last_gap='read_failed' AND coalesce(a.gap_at>a.read_at,false)),false) AS fresh
 FROM mcp_polls p LEFT JOIN connector_accounts a ON a.id=p.connector AND a.account=p.principal
 AND p.route=a.id||'.calendar' AND a.id ~ '^google_[0-9a-f]{16}$' AND a.account LIKE 'mcp:%'
 WHERE p.route LIKE '%.calendar'
 UNION ALL
 SELECT a.id,a.account,a.resources,a.owner_context,a.display_label,
 coalesce(a.seen_at>now()-interval '60 seconds' AND a.read_at>now()-interval '5 minutes'
 AND NOT (a.last_gap='read_failed' AND coalesce(a.gap_at>a.read_at,false)),false)
 FROM connector_accounts a
 WHERE (a.id='google' OR (a.id ~ '^google_[0-9a-f]{16}$' AND a.account NOT LIKE 'mcp:%'))
 AND EXISTS (SELECT FROM jsonb_array_elements(a.resources) r WHERE r->>'id' LIKE 'calendar:%'))`

// Event content requires both a current account and permission to show the
// individual resource. Occupancy is computed separately, before this mute.
const calendarResources = `(SELECT a.id AS source,a.account,r->>'id' AS resource,r AS observation,
 CASE WHEN a.id='google' THEN '' ELSE coalesce(a.owner_context->>'area','') END AS account_area,
 CASE WHEN a.id='google' THEN '' ELSE a.display_label END AS account_label
 FROM ` + calendarAccounts + ` a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.fresh AND r->>'id' LIKE 'calendar:%' AND coalesce(r->>'version','')<>''
 AND NOT coalesce((r->>'excluded')::boolean,false) AND NOT coalesce((r->'booking'->>'excluded')::boolean,false)
 AND NOT EXISTS(SELECT FROM notification_preferences n WHERE n.connector=a.id AND n.account=a.account AND n.choice='mute' AND n.subject=r->>'id')) entries`

func areaCalendar(ctx context.Context, tx pgx.Tx, from, until time.Time, area string) ([]briefItem, error) {
	appointments, err := areaAppointments(ctx, tx, from, until, from, area)
	if err != nil {
		return nil, err
	}
	return calendarItems(appointments, from), nil
}

// areaAppointments returns the entries an agenda may show at the observed
// time. An area outside its hours stays out.
func areaAppointments(ctx context.Context, tx pgx.Tx, from, until, observed time.Time, area string) ([]appointment, error) {
	appointments, err := calendarAppointments(ctx, tx, from, until, area)
	if err != nil {
		return nil, err
	}
	open := map[string]bool{"": true}
	allowed := appointments[:0]
	for _, event := range appointments {
		if _, ok := open[event.area]; !ok {
			var permitted bool
			if err := tx.QueryRow(ctx, "SELECT attention_allowed($1,$2::text::timestamp,false)", event.area, wall(observed)).Scan(&permitted); err != nil {
				return nil, err
			}
			open[event.area] = permitted
		}
		if open[event.area] {
			allowed = append(allowed, event)
		}
	}
	return allowed, nil
}

// calendarAppointments ignores when an area may interrupt. Use it to
// understand the day, never to show an entry.
func calendarAppointments(ctx context.Context, tx pgx.Tx, from, until time.Time, area string) ([]appointment, error) {
	links, err := calendarLinks(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT resource,observation->>'state',source,account_area,account_label,observation->'meeting' FROM `+calendarResources+` ORDER BY source,resource`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var appointments []appointment
	for rows.Next() {
		var id, raw, source, assigned, label string
		var invite *connector.Meeting
		if err := rows.Scan(&id, &raw, &source, &assigned, &label, &invite); err != nil {
			return nil, err
		}
		event, ok := parseAppointment(raw, from.Location())
		if !ok || !event.busy || !event.end.After(from) || !event.start.Before(until) {
			continue
		}
		current := links
		if source != "google" {
			current = nil
		}
		if !matchesAccountCalendar(current, area, assigned, id, event.title) {
			continue
		}
		if label != "" {
			event.title = event.title + " · " + label
		}
		event.invited = invite != nil && invite.Valid()
		event.area = assigned
		if source == "google" {
			event.area = calendarArea(links, id, event.title)
		}
		appointments = append(appointments, event)
	}
	return appointments, rows.Err()
}

func calendarItems(events []appointment, from time.Time) []briefItem {
	// Don't let all-day context displace timed entries from a full agenda.
	const limit = 5
	slices.SortStableFunc(events, func(a, b appointment) int {
		if len(events) > limit && a.allDay != b.allDay {
			if a.allDay {
				return 1
			}
			return -1
		}
		return a.start.Compare(b.start)
	})
	var result []briefItem
	var end time.Time
	var busy string
	for _, event := range events {
		when := event.start.In(from.Location()).Format("15:04")
		if event.allDay {
			when = "All day"
		} else if event.start.Before(from) {
			when = "In progress"
		}
		conflict := !event.allDay && event.start.Before(end)
		if !event.allDay {
			if conflict {
				until := end
				if event.end.Before(until) {
					until = event.end
				}
				when += " · Overlap with “" + busy + "” until " + until.In(from.Location()).Format("15:04")
			}
			if event.end.After(end) {
				end, busy = event.end, event.title
			}
		}
		result = append(result, briefItem{
			kind: "calendar", body: when + "  " + event.title, main: true,
			calendar: calendarFacts{allDay: event.allDay, conflict: conflict, canPrepare: event.invited && !event.allDay && event.start.After(from)},
		})
		if len(result) == limit {
			break
		}
	}
	return result
}
