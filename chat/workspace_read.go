package chat

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/content"
)

type workspaceRow struct {
	Workspace
	identityKey string
	evidence    map[string]string
	work        workFacts
}

// Keep each SQL expression next to its destination. The query is assembled
// once and every read scans into its own row in the same order.
func (w *workspaceRow) columns(add func(string, any)) {
	add(workspaceAssessments, &w.assessments)
	add(workflowRows, &w.Workflows)
	add(peopleRows, &w.People)
	add(knowledgeRows, &w.Knowledge)
	add(assignmentRows, &w.Assignments)
	add(matterRows, &w.Nodes)
	add(reportRows, &w.Reports)
	add(ideaRows, &w.Ideas)

	add(`head`, &w.Version)
	add(`identity_key`, &w.identityKey)
	add(`identity_rev`, &w.Identity.Rev)
	add(`initiative`, &w.Initiative)
	add(`paused`, &w.Paused)
	add(workspaceSetupTurn, &w.SetupTurn)
	add(workspaceActiveBriefs, &w.ActiveBriefs)

	add(notificationAreas, &w.NotificationAreas)
	add(attentionJSON, &w.Attention)
	add(briefPlans, &w.Briefs)
	add(visibleSnoozes, &w.Snoozes)
	add(`hidden_tips`, &w.HiddenTips)
	add(investigationProgress, &w.Investigations)
	add(skillRows, &w.Skills)
	add(learningRows, &w.Learning)
	add(researchRatings, &w.ResearchRatings)

	add(dateRows, &w.dates)
	add(recordCounts, &w.Records)
	add(reviewRows, &w.reviews)
	add(recentChoices, &w.Choices)
	add(visibleScenarios, &w.Scenarios)
	add(workspaceEvidenceRows, &w.evidence)

	add(visibleShortlists, &w.Shortlists)
	add(visibleSources, &w.Sources)
	add(visibleMonitors, &w.Monitors)
	add(visibleDecisions, &w.Decisions)
	add(visibleLinks, &w.Links)
	add(visibleConnections, &w.Connections)
	add(visibleFiles, &w.Files)
	add(workspaceCommitments, &w.Commitments)
	add(highlights, &w.Highlights)
	add(visibleRules, &w.Rules)

	add(workspaceDocuments, &w.Documents)
	add(workspaceNotifications, &w.Notifications)
	add(workspaceWatches, &w.Watches)
	add(codingThreads, &w.coding)

	add(workFactRows, &w.work)
	add(workspaceTopics, &w.Topics)
	add(workspaceTasks, &w.Tasks)
	add(workspaceRequests, &w.Requests)
	add(workspaceSchedules, &w.Schedules)
	add(workspaceActivity, &w.Activity)
}

var workspaceQuery, workspaceColumnCount = func() (string, int) {
	var w workspaceRow
	var columns []string
	w.columns(func(sql string, _ any) { columns = append(columns, sql) })
	return "SELECT " + strings.Join(columns, ",") + " FROM sync_clock JOIN chat_automation USING(singleton) WHERE singleton", len(columns)
}()

func readWorkspace(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*Workspace, error) {
	var w workspaceRow
	dest := make([]any, 0, workspaceColumnCount)
	w.columns(func(_ string, field any) { dest = append(dest, field) })
	if err := db.QueryRow(ctx, workspaceQuery).Scan(dest...); err != nil {
		return nil, err
	}
	w.suggestConnections()
	w.Work = workItems(&w.Workspace, w.work)
	for _, t := range w.coding {
		if card := t.Widget(); card.Clean() == nil {
			w.Widgets = append(w.Widgets, card)
		}
	}
	identity, e := readIdentity(w.identityKey)
	if e != nil {
		return nil, e
	}
	w.Identity.Name, w.Identity.Color = identity.Name, identity.Color
	for i := range w.Skills {
		if e := loadMarkdown(content.Skill, w.Skills[i].Title, &w.Skills[i].Body); e != nil {
			return nil, e
		}
	}
	for i, t := range w.Topics {
		if t.Budget != nil {
			w.Topics[i].Budget.summarize(t.Limits)
		}
	}
	for i := range w.Connections {
		c := &w.Connections[i]
		manifest := connector.Capability(c.ID)
		if manifest.Name != "" {
			if agenttools.Provider(c.ID) != c.ID {
				c.Name = manifest.Name + " · " + c.Name
			} else {
				c.Name = manifest.Name
			}
			c.Reads = manifest.Reads
			c.Actions = map[string]string{}
			for _, op := range c.Operations {
				if label := manifest.Writes[op]; label != "" {
					c.Actions[op] = label
				}
			}
		}
	}
	w.comparePlans()
	annotateLists(&w.Workspace)
	w.optionImpacts()
	w.recommendations(w.evidence)
	w.evidence = nil
	w.showReviews(time.Now())
	return &w.Workspace, nil
}

const workspaceAssessments = `(SELECT jsonb_object_agg('priorities:offers:'||split_part(job_key,':',3),result)
 FROM agent_jobs WHERE job_key LIKE 'priorities:offers:%' AND state='ready' AND expires_at>now())`

const workspaceSetupTurn = `coalesce((SELECT e.message_id::text FROM chat_entries e
 WHERE e.state IN ('queued','running') AND ((e.setup_role IS NOT NULL AND NOT ` + setupPending + `) OR EXISTS(
 SELECT FROM chat_schedule_runs r JOIN chat_schedules sc ON sc.id=r.schedule_id
 WHERE r.turn_id=e.message_id AND r.outcome='running' AND sc.assistant_check->>'slot'='welcome'))
 ORDER BY e.seq LIMIT 1),'')`

const workspaceActiveBriefs = `(SELECT coalesce(jsonb_agg(jsonb_build_object('id',j.id,'topicId',j.topic_id,'kind',j.kind) ORDER BY j.claimed_at,j.id),'[]')
 FROM agent_jobs j JOIN topics t ON t.id=j.topic_id WHERE j.state='running' AND j.kind IN ('morning','preparation','meeting')
 AND j.expires_at>now() AND t.state='active' AND (t.is_chat OR t.in_workspace))`

const workspaceEvidenceRows = `coalesce(` + availableEvidence + `,'{}'::jsonb) || coalesce((SELECT jsonb_object_agg(s.id,d.fingerprint) FROM project_scenarios s JOIN opportunity_dismissals d ON d.source_id=s.id),'{}'::jsonb)`

const workspaceDocuments = `(SELECT jsonb_agg(` + documentInfo + ` ORDER BY coalesce(d.updated_at,d.created_at) DESC,d.id) FROM (SELECT id,title,topic_id,rev,outdated,following,source_kind,checked_at,updated_at,created_at FROM chat_documents ORDER BY coalesce(updated_at,created_at) DESC,id LIMIT 100) d)`

const workspaceNotifications = `(SELECT coalesce(jsonb_agg(jsonb_build_object('id',n.id,'source',n.connector,'revision',n.revision,'rating',n.rating,'ratingRev',coalesce(n.rating_rev,0),'learned',n.learned,'evidence',n.evidence,'why',n.explanation,'suggestion',n.suggestion,'related',n.link,'canDraft',n.can_draft,'label',n.label,'preference',n.saved,'choice',n.choice,'messageId',coalesce(n.message_id::text,''))),'[]') FROM (
 SELECT e.id,e.explanation,e.suggestion,
 CASE WHEN fb.rating IN ('helpful','dismissed') THEN fb.rating END AS rating, fb.revision AS rating_rev,
 CASE WHEN e.stage='investigate' THEN (SELECT summary FROM finding_evidence fe WHERE fe.event_id=e.id)
 WHEN e.evidence_key IS NOT NULL THEN (SELECT CASE WHEN e.evidence_service='homeassistant' THEN 'Home Assistant · No tracked people at home' WHEN e.evidence_service='google' THEN 'Calendar · '||(r->>'state') ELSE initcap(b.id)||' · '||e.evidence_key||' · '||(r->>'state') END
 FROM connector_accounts b CROSS JOIN LATERAL jsonb_array_elements(b.resources) r WHERE b.id=e.evidence_service AND b.account=e.evidence_account AND b.seen_at>now()-interval '90 seconds' AND r->>'id'=e.evidence_key AND r->>'version'=e.evidence_rev LIMIT 1) END AS evidence,
 coalesce(e.related_issue,'') AS link,
 e.state='delivered' AND e.related_issue IS NOT NULL AND e.related_version IS NOT NULL AND EXISTS(
 SELECT FROM connector_accounts l WHERE l.id='linear' AND l.account=e.related_owner AND 'create_comment'=ANY(l.operations)
 AND l.resources @> jsonb_build_array(jsonb_build_object('id',e.related_issue,'version',e.related_version,'writable',true))
 AND a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version))
 ) AS can_draft,(e.id IS NOT DISTINCT FROM pref.event_id OR e.id IS NOT DISTINCT FROM lb.event_id) AS saved,coalesce(w.title,e.mail_sender,e.resource_id) AS label,p.choice,e.message_id,e.connector,pref.revision,lb.event_id IS NOT NULL AS learned FROM connector_events e JOIN wake_preferences p USING(id)
 LEFT JOIN notification_preferences pref ON pref.connector=e.connector AND pref.account=e.account AND pref.subject=p.subject
 LEFT JOIN delivery_feedback fb ON fb.event_id=e.id
 LEFT JOIN learned_brief lb ON lb.connector=e.connector AND lb.account=e.account AND lb.subject=p.subject
 JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 LEFT JOIN home_watches w ON e.watch_id=w.id
 WHERE p.subject<>'' AND (w.id IS NOT NULL OR e.watch_id IS NULL)
 AND (e.state IN ('delivered','deferred') OR e.id=pref.event_id OR e.id=lb.event_id)
 ORDER BY saved DESC,e.received_at DESC LIMIT (150+(SELECT count(*) FROM notification_preferences)+(SELECT count(*) FROM learned_brief))) n)`

const workspaceWatches = `(SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'topicId',topic_id,'messageId',message_id,'title',title,'conditions',conditions,'routine',routine,'since',date_trunc('second',since),'hold',hold_seconds,'cooldown',cooldown,'expires',date_trunc('second',expires),'last',date_trunc('second',last_fire),'paused',paused,'rev',rev) ORDER BY title,id),'[]') FROM home_watches WHERE expires IS NULL OR expires>now())`

const workspaceTopics = `COALESCE((SELECT jsonb_agg(jsonb_build_object('id',id,'title',name,'status',status_line,'goal',goal,'nextStep',next_step,'blocker',blocker,
            'managedPaused',managed_paused,'managedGoal',managed_goal,'milestonesPlanned',milestones_planned,'taskCount',coalesce(tasks.total,0),'completedCount',coalesce(tasks.done,0),
            'context',` + ownerContext + `,'budget',cost_plan,'limits',nullif(project_limits,'{}'::jsonb),'memoryVersion',(SELECT version FROM chat_memory WHERE chat_id=topics.id),'pinned',pinned,'lastReply',last_reply_seq,'archived',state='archived','rev',work_rev) ORDER BY last_activity_at DESC,id)
            FROM topics LEFT JOIN (SELECT topic_id,count(*) AS total,count(*) FILTER(WHERE state='done') AS done FROM chat_tasks WHERE state<>'cancelled' GROUP BY topic_id) tasks ON tasks.topic_id=topics.id WHERE in_workspace),'[]')`

const workspaceTasks = `COALESCE((SELECT jsonb_agg(jsonb_build_object('id',t.id,'topicId',t.topic_id,'title',t.title,
            'status',t.status,'state',t.state,'rev',t.rev,'plan',` + taskPlan + `,'result',left(m.body,2048),
            'originMessage',t.origin_message,'turnId',CASE WHEN t.state IN ('queued','running') THEN t.turn_id END) ORDER BY coalesce(t.plan_at,t.updated_at) DESC,t.plan_position,t.id)
            FROM chat_tasks t LEFT JOIN messages m ON m.id=t.result_id
            WHERE t.state NOT IN ('done','cancelled') OR t.id IN
              (SELECT id FROM chat_tasks WHERE state IN ('done','cancelled') ORDER BY updated_at DESC,id LIMIT 100)),'[]')`

const workspaceRequests = `COALESCE((SELECT jsonb_agg(` + requestCard + ` ORDER BY r.created_at DESC,r.id)
            FROM chat_requests r WHERE ` + awaitingOwner + ` OR r.id IN
              (SELECT id FROM chat_requests WHERE state<>'pending' ORDER BY resolved_at DESC,id LIMIT 50)
              OR (r.response_seq IS NOT NULL AND EXISTS
                  (SELECT FROM chat_entries WHERE message_id=r.message_id AND state IN ('queued','running')))),'[]')`

const workspaceSchedules = `COALESCE((SELECT jsonb_agg(` + scheduleFields + ` || coalesce((SELECT jsonb_build_object('visitedSites',visited_sites,'searchQueries',search_queries)
          FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running'),'{}'::jsonb) ORDER BY s.due_at,s.id)` + activeSchedules + `),'[]')`

const workspaceActivity = `COALESCE((SELECT jsonb_agg(jsonb_build_object('id',r.id,'scheduleId',s.id,'kind',s.kind,'cadence',s.cadence,'topicId',s.topic_id,'detail',r.detail,'outcome',r.outcome,
          'failure',CASE WHEN r.outcome='failed' THEN coalesce((SELECT nullif(run_info->>'reason','') FROM chat_entries WHERE message_id=r.turn_id),'interrupted') END,
          'retries',r.retries,'completedParts',(SELECT count(*) FROM jsonb_object_keys(r.checkpoints)),
          'totalParts',greatest(0,r.reserved-1),'retryRev',CASE WHEN ` + retryableResearch + ` THEN s.rev END,
          'findings',CASE WHEN s.kind='research' AND r.outcome='deferred' AND NOT s.cancelled AND NOT s.superseded
              AND rt.state='active' AND rt.in_workspace AND rt.limits_rev=r.limits_rev
              AND NOT EXISTS(SELECT FROM plan_readiness p WHERE p.schedule_id=s.id AND (` + staleStep + ` OR (SELECT initiative='Quiet' FROM chat_automation)))
              THEN b.body END,
          'documentId',CASE WHEN s.kind='research' AND r.outcome='delivered' THEN doc.id END,
          'visitedSites',r.visited_sites,'searchQueries',r.search_queries,'sourceLinks',r.source_links,'scheduledFor',date_trunc('second',r.scheduled_for),'startedAt',date_trunc('second',r.started_at)) ORDER BY r.started_at DESC)
          FROM (SELECT * FROM chat_schedule_runs ORDER BY started_at DESC,id LIMIT 50) r JOIN chat_schedules s ON s.id=r.schedule_id
 JOIN topics rt ON rt.id=s.topic_id
 LEFT JOIN brief_items b ON b.source_id=r.id AND b.kind='schedule' AND b.topic_id=s.topic_id
 LEFT JOIN research_editions ed ON ed.schedule_id=s.id
 LEFT JOIN chat_documents doc ON doc.id=ed.document_id AND doc.topic_id=s.topic_id AND doc.message_id=r.message_id),'[]')`
