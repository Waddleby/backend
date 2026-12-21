package chat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
	"waddleby.local/waddleby/connector"
	"waddleby.local/waddleby/content"
	"waddleby.local/waddleby/turn"
)

type WorkTopic struct {
	ManagedPaused     bool           `json:"managedPaused,omitzero"`
	ManagedGoal       string         `json:"managedGoal,omitempty"`
	MilestonesPlanned bool           `json:"milestonesPlanned,omitzero"`
	Context           *TopicContext  `json:"context,omitempty"`
	ReferenceMatches  []string       `json:"referenceMatches,omitempty"`
	ScenarioMatches   []string       `json:"scenarioMatches,omitempty"`
	Budget            *Budget        `json:"budget,omitempty"`
	Limits            *ProjectLimits `json:"limits,omitempty"`
	TaskCount         int            `json:"taskCount,omitzero"`
	CompletedCount    int            `json:"completedCount,omitzero"`
	MemoryVersion     int64          `json:"memoryVersion,omitzero"`
	Goal              string         `json:"goal,omitempty"`
	Next              string         `json:"nextStep,omitempty"`
	Blocker           string         `json:"blocker,omitempty"`
	LastReply         int64          `json:"lastReply,omitzero"`
	ID                string         `json:"id"`
	Title             string         `json:"title"`
	Status            string         `json:"status"`
	Pinned            bool           `json:"pinned"`
	Archived          bool           `json:"archived"`
	Rev               int64          `json:"rev"`
}

type WorkTask struct {
	Main   bool      `json:"main,omitzero"`
	Plan   *TaskPlan `json:"plan,omitempty"`
	Origin string    `json:"originMessage,omitempty"`
	Turn   string    `json:"turnId,omitempty"`
	ID     string    `json:"id"`
	Topic  string    `json:"topicId"`
	Title  string    `json:"title"`
	Status string    `json:"status"`
	State  string    `json:"state"`
	Rev    int64     `json:"rev"`
	Result string    `json:"result,omitempty"`
}

type Request struct {
	Selections    []string `json:"selections,omitempty"`
	createdTasks  map[string]string
	memorySources []string
	Evidence      string              `json:"evidence,omitempty"`
	CanReview     bool                `json:"canReview,omitempty"`
	Blocked       string              `json:"blocked,omitempty"`
	Digest        string              `json:"digest,omitempty"`
	Before        string              `json:"before,omitempty"`
	Observed      string              `json:"observed,omitempty"`
	ReceiptReason string              `json:"receiptReason,omitempty"`
	CanRetry      bool                `json:"canRetry,omitempty"`
	Checked       bool                `json:"checked,omitempty"`
	Account       string              `json:"account,omitempty"`
	Delivery      string              `json:"delivery,omitempty"`
	Answer        string              `json:"answer,omitempty"`
	Continuation  string              `json:"continuation,omitempty"`
	ID            string              `json:"id"`
	Topic         string              `json:"topicId"`
	Message       string              `json:"messageId"`
	Task          string              `json:"taskId,omitempty"`
	State         string              `json:"state"`
	Proposal      agenttools.Proposal `json:"proposal"`
	TargetRev     int64               `json:"targetRev"`
}

type NotificationRule struct {
	Rating     string `json:"rating,omitempty"`
	RatingRev  int64  `json:"ratingRev,omitzero"`
	Source     string `json:"source,omitempty"`
	Revision   int64  `json:"revision,omitzero"`
	Learned    bool   `json:"learned,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
	Why        string `json:"why,omitempty"`
	Suggestion string `json:"suggestion,omitempty"`
	Related    string `json:"related,omitempty"`
	CanDraft   bool   `json:"canDraft,omitempty"`
	Preference bool   `json:"preference,omitempty"`
	ID         string `json:"id"`
	Label      string `json:"label"`
	Choice     string `json:"choice"`
	Message    string `json:"messageId"`
}

// ActiveBrief exposes progress without planner inputs or private meeting details.
type ActiveBrief struct {
	ID    string `json:"id"`
	Topic string `json:"topicId"`
	Kind  string `json:"kind"`
}
type Workspace struct {
	tradeoffs         []priorityGroup
	assessments       map[string]string
	Workflows         []Workflow         `json:"workflows,omitempty"`
	People            []PersonProfile    `json:"people,omitempty"`
	Knowledge         []KnowledgeEdge    `json:"knowledge,omitempty"`
	Programs          []Document         `json:"programs,omitempty"`
	Nodes             []MatterNode       `json:"matterNodes,omitempty"`
	Reports           []Report           `json:"reports,omitempty"`
	Ideas             []RoutineIdea      `json:"routineIdeas,omitempty"`
	Learning          []Learning         `json:"learning,omitempty"`
	SetupTurn         string             `json:"setupTurn,omitempty"`
	ActiveBriefs      []ActiveBrief      `json:"activeBriefs,omitempty"`
	NotificationAreas []NotificationArea `json:"notificationAreas,omitempty"`
	Identity          Identity           `json:"identity"`
	Attention         Attention          `json:"attention"`
	Briefs            []BriefPlan        `json:"briefPlans,omitempty"`
	Snoozes           []Snooze           `json:"snoozes"`
	Investigations    []Investigation    `json:"investigations,omitempty"`
	HiddenTips        []string           `json:"hiddenTips"`
	Skills            []PersonalSkill    `json:"personalSkills,omitempty"`
	dates             []projectDate
	ResearchRatings   []ResearchRating `json:"researchRatings,omitempty"`
	Records           []RecordCount    `json:"records,omitempty"`
	reviews           []reviewState
	Reviews           []ProjectReview    `json:"reviews,omitempty"`
	Choices           []ProjectChoice    `json:"choices,omitempty"`
	Scenarios         []ProjectScenario  `json:"scenarios,omitempty"`
	Opportunities     []Opportunity      `json:"opportunities,omitempty"`
	Shortlists        []Shortlist        `json:"shortlists,omitempty"`
	Sources           []SignalSource     `json:"planSources,omitempty"`
	Monitors          []WebMonitor       `json:"monitors,omitempty"`
	Decisions         []projectDecision  `json:"projectDecisions,omitempty"`
	Links             []Link             `json:"links,omitempty"`
	Connections       []Connection       `json:"connections,omitempty"`
	Files             []ChatFile         `json:"files,omitempty"`
	Assignments       []Assignment       `json:"assignments,omitempty"`
	Commitments       []Commitment       `json:"commitments,omitempty"`
	Highlights        []Highlight        `json:"highlights,omitempty"`
	Rules             []DeliveryRule     `json:"deliveryRules,omitempty"`
	Documents         []Document         `json:"documents,omitempty"`
	Notifications     []NotificationRule `json:"notifications,omitempty"`
	Watches           []struct {
		Routine    agenttools.Routine `json:"routine"`
		Since      *time.Time         `json:"since,omitempty"`
		ID         string             `json:"id"`
		Topic      string             `json:"topicId"`
		Message    string             `json:"messageId"`
		Title      string             `json:"title"`
		Conditions []string           `json:"conditions"`
		Hold       int                `json:"hold"`
		Cooldown   int                `json:"cooldown"`
		Expires    *time.Time         `json:"expires"`
		Last       *time.Time         `json:"last"`
		Paused     bool               `json:"paused"`
		Rev        int64              `json:"rev"`
	} `json:"watches,omitempty"`
	Initiative string        `json:"initiative"`
	Paused     bool          `json:"paused"`
	Schedules  []Schedule    `json:"schedules"`
	Activity   []ScheduleRun `json:"scheduleActivity"`
	Version    int64         `json:"version"`
	Topics     []WorkTopic   `json:"topics"`
	Tasks      []WorkTask    `json:"tasks"`
	Requests   []Request     `json:"requests"`
}

// Project the same card into live workspace updates and paged history.
// Keep legacy internal arguments (especially saved notes) private after resolution.
const requestCard = `jsonb_build_object('id',r.id,'topicId',r.topic_id,'messageId',r.message_id,
    'canReview',EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason='' AND can_send AND r.proposal->>'destination'<>''),
    'blocked',coalesce((SELECT reason FROM approval_status WHERE request_id=r.id),(SELECT reason FROM booking_status WHERE request_id=r.id),''),
    'digest',(SELECT digest FROM connector_writes WHERE request_id=r.id),
    'evidence',CASE WHEN r.state='pending' AND r.proposal->>'tool'='connector_write' THEN
        (SELECT summary FROM finding_evidence fe JOIN connector_writes cw ON fe.event_id::text=cw.binding->>'investigation'
           WHERE cw.request_id=r.id) END,
    'before',(SELECT before_state FROM connector_writes WHERE request_id=r.id),
    'observed',(SELECT observation FROM connector_writes WHERE request_id=r.id),
    'receiptReason',(SELECT receipt_reason FROM connector_writes WHERE request_id=r.id),
    'canRetry',EXISTS(SELECT FROM connector_writes WHERE request_id=r.id AND connector='homeassistant' AND (state='failed' OR state='expired' AND receipt_reason='changed') AND NOT retried),
    'checked',EXISTS(SELECT FROM connector_writes WHERE request_id=r.id AND checked_at IS NOT NULL),'account',(SELECT account FROM connector_writes WHERE request_id=r.id),'delivery',(SELECT state FROM connector_writes WHERE request_id=r.id),'taskId',r.task_id,'state',r.state,'answer',r.answer,'selections',r.selections,'targetRev',CASE WHEN r.draft_rev>0 THEN r.draft_rev ELSE r.target_rev END,
    'continuation',CASE WHEN r.response_seq IS NOT NULL THEN
        (SELECT state FROM chat_entries WHERE message_id=r.message_id AND state IN ('queued','running','failed')) END,
    'proposal', CASE WHEN r.proposal->>'tool'='booking_draft' AND r.state='pending'
        THEN r.proposal || jsonb_strip_nulls(jsonb_build_object('title',r.draft_subject,'detail',r.draft_body))
        WHEN r.state='pending' OR r.proposal->>'tool' IN ('ask_feedback','ask_permission','connector_write')
        THEN r.proposal ELSE r.proposal - 'destination' - 'detail' - 'tasks' - 'title' - 'status' END)`

// Read the cursor and projections from one PostgreSQL snapshot. Completion
// text remains in the conversation. Return a short extract for the task list.
func readWorkspace(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) (*Workspace, error) {
	var w Workspace
	var identityKey string
	var evidence map[string]string
	err := db.QueryRow(ctx, `SELECT (SELECT jsonb_object_agg('priorities:offers:'||split_part(job_key,':',3),result)
 FROM agent_jobs WHERE job_key LIKE 'priorities:offers:%' AND state='ready' AND expires_at>now()),`+workflowRows+`,`+peopleRows+`,`+knowledgeRows+`,`+assignmentRows+`,`+programRows+`,`+matterRows+`,`+ideaRows+`,head,identity_key,identity_rev,initiative,paused,
 coalesce((SELECT e.message_id::text FROM chat_entries e
 WHERE e.state IN ('queued','running') AND ((e.setup_role IS NOT NULL AND NOT `+setupPending+`) OR EXISTS(
 SELECT FROM chat_schedule_runs r JOIN chat_schedules sc ON sc.id=r.schedule_id
 WHERE r.turn_id=e.message_id AND r.outcome='running' AND sc.assistant_check->>'slot'='welcome'))
 ORDER BY e.seq LIMIT 1),''),
 (SELECT coalesce(jsonb_agg(jsonb_build_object('id',j.id,'topicId',j.topic_id,'kind',j.kind) ORDER BY j.claimed_at,j.id),'[]')
 FROM agent_jobs j JOIN topics t ON t.id=j.topic_id WHERE j.state='running' AND j.kind IN ('morning','preparation','meeting')
 AND j.expires_at>now() AND t.state='active' AND (t.is_chat OR t.in_workspace)),`+notificationAreas+`,`+attentionJSON+`,`+briefPlans+`,`+visibleSnoozes+`,hidden_tips,`+investigationProgress+`,`+skillRows+`,`+learningRows+`,`+researchRatings+`,`+dateRows+`,`+recordCounts+`,`+reviewRows+`,`+recentChoices+`,`+visibleScenarios+`,coalesce(`+availableEvidence+`,'{}'::jsonb) || coalesce((SELECT jsonb_object_agg(s.id,d.fingerprint) FROM project_scenarios s JOIN opportunity_dismissals d ON d.source_id=s.id),'{}'::jsonb),`+visibleShortlists+`,`+visibleSources+`,`+visibleMonitors+`,`+visibleDecisions+`,`+visibleLinks+`,`+visibleConnections+`,`+visibleFiles+`,`+workspaceCommitments+`,`+highlights+`,`+visibleRules+`,
 (SELECT jsonb_agg(`+documentInfo+` ORDER BY coalesce(d.updated_at,d.created_at) DESC,d.id) FROM (SELECT id,title,topic_id,rev,is_program,pinned_app,app_alerts,outdated,following,source_kind,checked_at,updated_at,created_at FROM chat_documents ORDER BY pinned_app DESC, coalesce(updated_at,created_at) DESC,id LIMIT 100) d),
 (SELECT coalesce(jsonb_agg(jsonb_build_object('id',n.id,'source',n.connector,'revision',n.revision,'rating',n.rating,'ratingRev',coalesce(n.rating_rev,0),'learned',n.learned,'evidence',n.evidence,'why',n.explanation,'suggestion',n.suggestion,'related',n.link,'canDraft',n.can_draft,'label',n.label,'preference',n.saved,'choice',n.choice,'messageId',coalesce(n.message_id::text,''))),'[]') FROM (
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
 ORDER BY saved DESC,e.received_at DESC LIMIT (150+(SELECT count(*) FROM notification_preferences)+(SELECT count(*) FROM learned_brief))) n),
 (SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'topicId',topic_id,'messageId',message_id,'title',title,'conditions',conditions,'routine',routine,'since',date_trunc('second',since),'hold',hold_seconds,'cooldown',cooldown,'expires',date_trunc('second',expires),'last',date_trunc('second',last_fire),'paused',paused,'rev',rev) ORDER BY title,id),'[]') FROM home_watches WHERE expires IS NULL OR expires>now()),
        COALESCE((SELECT jsonb_agg(jsonb_build_object('id',id,'title',name,'status',status_line,'goal',goal,'nextStep',next_step,'blocker',blocker,
            'managedPaused',managed_paused,'managedGoal',managed_goal,'milestonesPlanned',milestones_planned,'taskCount',coalesce(tasks.total,0),'completedCount',coalesce(tasks.done,0),
            'context',`+ownerContext+`,'budget',cost_plan,'limits',nullif(project_limits,'{}'::jsonb),'memoryVersion',(SELECT version FROM chat_memory WHERE chat_id=topics.id),'pinned',pinned,'lastReply',last_reply_seq,'archived',state='archived','rev',work_rev) ORDER BY last_activity_at DESC,id)
            FROM topics LEFT JOIN (SELECT topic_id,count(*) AS total,count(*) FILTER(WHERE state='done') AS done FROM chat_tasks WHERE state<>'cancelled' GROUP BY topic_id) tasks ON tasks.topic_id=topics.id WHERE in_workspace),'[]'),
        COALESCE((SELECT jsonb_agg(jsonb_build_object('id',t.id,'topicId',t.topic_id,'title',t.title,
            'status',t.status,'state',t.state,'rev',t.rev,'plan',`+taskPlan+`,'result',left(m.body,2048),
            'originMessage',t.origin_message,'turnId',CASE WHEN t.state IN ('queued','running') THEN t.turn_id END) ORDER BY coalesce(t.plan_at,t.updated_at) DESC,t.plan_position,t.id)
            FROM chat_tasks t LEFT JOIN messages m ON m.id=t.result_id
            WHERE t.state NOT IN ('done','cancelled') OR t.id IN
              (SELECT id FROM chat_tasks WHERE state IN ('done','cancelled') ORDER BY updated_at DESC,id LIMIT 100)),'[]'),
        COALESCE((SELECT jsonb_agg(`+requestCard+` ORDER BY r.created_at DESC,r.id)
            FROM chat_requests r WHERE `+awaitingOwner+` OR r.id IN
              (SELECT id FROM chat_requests WHERE state<>'pending' ORDER BY resolved_at DESC,id LIMIT 50)
              OR (r.response_seq IS NOT NULL AND EXISTS
                  (SELECT FROM chat_entries WHERE message_id=r.message_id AND state IN ('queued','running')))),'[]'),
        COALESCE((SELECT jsonb_agg(`+scheduleFields+` || coalesce((SELECT jsonb_build_object('visitedSites',visited_sites,'searchQueries',search_queries)
          FROM chat_schedule_runs WHERE schedule_id=s.id AND outcome='running'),'{}'::jsonb) ORDER BY s.due_at,s.id)`+activeSchedules+`),'[]'),
        COALESCE((SELECT jsonb_agg(jsonb_build_object('id',r.id,'scheduleId',s.id,'kind',s.kind,'cadence',s.cadence,'topicId',s.topic_id,'detail',r.detail,'outcome',r.outcome,
          'failure',CASE WHEN r.outcome='failed' THEN coalesce((SELECT nullif(run_info->>'reason','') FROM chat_entries WHERE message_id=r.turn_id),'interrupted') END,
          'retries',r.retries,'completedParts',(SELECT count(*) FROM jsonb_object_keys(r.checkpoints)),
          'totalParts',greatest(0,r.reserved-1),'retryRev',CASE WHEN `+retryableResearch+` THEN s.rev END,
          'findings',CASE WHEN s.kind='research' AND r.outcome='deferred' AND NOT s.cancelled AND NOT s.superseded
              AND rt.state='active' AND rt.in_workspace AND rt.codex_visible AND rt.limits_rev=r.limits_rev
              AND NOT EXISTS(SELECT FROM plan_readiness p WHERE p.schedule_id=s.id AND (`+staleStep+` OR (SELECT initiative='Quiet' FROM chat_automation)))
              THEN b.body END,
          'documentId',CASE WHEN s.kind='research' AND r.outcome='delivered' THEN doc.id END,
          'visitedSites',r.visited_sites,'searchQueries',r.search_queries,'sourceLinks',r.source_links,'scheduledFor',date_trunc('second',r.scheduled_for),'startedAt',date_trunc('second',r.started_at)) ORDER BY r.started_at DESC)
          FROM (SELECT * FROM chat_schedule_runs ORDER BY started_at DESC,id LIMIT 50) r JOIN chat_schedules s ON s.id=r.schedule_id
 JOIN topics rt ON rt.id=s.topic_id
 LEFT JOIN brief_items b ON b.source_id=r.id AND b.kind='schedule' AND b.topic_id=s.topic_id
 LEFT JOIN research_editions ed ON ed.schedule_id=s.id
 LEFT JOIN chat_documents doc ON doc.id=ed.document_id AND doc.topic_id=s.topic_id AND doc.message_id=r.message_id),'[]')
        FROM sync_clock JOIN chat_automation USING(singleton) WHERE singleton`).Scan(&w.assessments, &w.Workflows, &w.People, &w.Knowledge, &w.Assignments, &w.Programs, &w.Nodes, &w.Reports, &w.Ideas, &w.Version, &identityKey, &w.Identity.Rev, &w.Initiative, &w.Paused, &w.SetupTurn, &w.ActiveBriefs, &w.NotificationAreas, &w.Attention, &w.Briefs, &w.Snoozes, &w.HiddenTips, &w.Investigations, &w.Skills, &w.Learning, &w.ResearchRatings, &w.dates, &w.Records, &w.reviews, &w.Choices, &w.Scenarios, &evidence, &w.Shortlists, &w.Sources, &w.Monitors, &w.Decisions, &w.Links, &w.Connections, &w.Files, &w.Commitments, &w.Highlights, &w.Rules, &w.Documents, &w.Notifications, &w.Watches, &w.Topics, &w.Tasks, &w.Requests, &w.Schedules, &w.Activity)
	if err == nil {
		w.suggestConnections()
		identity, e := readIdentity(identityKey)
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
		annotateLists(&w)
		w.optionImpacts()
		w.recommendations(evidence)
		w.showReviews(time.Now())
	}
	return &w, err
}

func publishWork(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `WITH tick AS (UPDATE sync_clock SET head=head+1 RETURNING head)
        INSERT INTO sync_batches(seq,refs) SELECT head,jsonb_build_array(jsonb_build_object('kind','workspace','rev',head::text)) FROM tick`)
	return err
}

// Allow references only to IDs visible at claim time. Do not pass requests,
// other topics' transcripts, results or memory from Main Chat into a topic.
func (j *Job) context(ctx context.Context, tx pgx.Tx) (string, error) {
	if !j.scheduled && !j.event && j.callback == "" {
		if err := j.loadFile(ctx, tx); err != nil {
			return "", err
		}
	}
	if j.meeting() {
		return "", nil
	}
	if err := j.loadRecords(ctx, tx); err != nil {
		return "", err
	}
	// Legacy private titles and notes never enter a later inference turn.
	// Select only eligible metadata, without reading request bodies or results.
	// Match only names the owner has already supplied. Costs, notes and
	// requirements stay with the project that will do the comparison.
	var matchText string
	if j.main && j.interactive && j.task == "" && j.callback == "" && j.file == nil && !currentOnly(j.owner) {
		matchText = j.owner
	}
	var w Workspace
	err := tx.QueryRow(ctx, `WITH visible AS (
        SELECT id,name,status_line,goal,managed_paused,managed_goal,next_step,blocker,pinned,work_rev,last_activity_at,cost_plan,context_state,context_area,context_role FROM topics
        WHERE in_workspace AND codex_visible AND state='active' AND ($1 OR id=$2)
        ORDER BY last_activity_at DESC,id LIMIT 16
    ), matches AS MATERIALIZED (
        SELECT DISTINCT topic_id,title FROM (
            SELECT topic_id,title FROM active_context_links
            UNION ALL
            SELECT topic_id,title FROM owner_evidence
              WHERE kind IN ('decisions','documents','research','records')
                AND state IN ('recorded','selected','current','observed') AND seq<$4
        ) labels
        WHERE $3::text<>'' AND topic_id IN (SELECT id FROM visible)
          AND char_length(title) BETWEEN 3 AND 160 AND strpos(lower($3),lower(title))>0
    ) SELECT COALESCE((SELECT jsonb_agg(jsonb_build_object('id',id,'title',name,'status',status_line,'goal',goal,'nextStep',next_step,'blocker',blocker,
        'managedPaused',managed_paused,'managedGoal',managed_goal,'referenceMatches',ARRAY(SELECT title FROM matches WHERE topic_id=visible.id ORDER BY length(title) DESC,title),
        'scenarioMatches',ARRAY(SELECT a.plan->>'title' FROM project_scenarios a
            WHERE $3::text<>'' AND a.topic_id=visible.id AND strpos(lower($3),lower(a.plan->>'title'))>0
            ORDER BY a.changed_at DESC,a.id),
        'context',`+promptContext+`,'pinned',pinned,'rev',work_rev,'budget',CASE WHEN id=$2 THEN cost_plan ELSE jsonb_build_object('rev',cost_plan->'rev') END) ORDER BY last_activity_at DESC,id) FROM visible),'[]'),
        COALESCE((SELECT jsonb_agg(jsonb_build_object('id',id,'topicId',topic_id,'title',title,
        'status',status,'state',state,'rev',rev,'main',$1 AND t.topic_id=$2,'plan',`+planHint+`) ORDER BY coalesce(plan_at,updated_at) DESC,plan_position,id)
        FROM (SELECT * FROM chat_tasks WHERE codex_visible AND state='open'
        AND (topic_id=$2 OR topic_id IN (SELECT id FROM visible)) ORDER BY coalesce(plan_at,updated_at) DESC,plan_position,id LIMIT 16) t),'[]')`,
		j.main, j.topic, matchText, j.seq).Scan(&w.Topics, &w.Tasks)
	if err != nil {
		return "", err
	}
	j.taskTargets = make(map[string]int64)
	j.targets = make(map[string]int64)
	var view struct {
		ActiveWorkflows  []string                    `json:"activeWorkflows,omitempty"`
		Workflow         []agenttools.WorkflowAction `json:"untrustedWorkflowDraft,omitempty"`
		Knowledge        []string                    `json:"knowledge,omitempty"`
		AssistantName    string                      `json:"assistantName,omitempty"`
		DayMode          string                      `json:"dayMode,omitempty"`
		Attention        *Attention                  `json:"attention,omitempty"`
		Profile          []profileEntry              `json:"profile,omitempty"`
		PendingQuestions []openQuestion              `json:"pendingQuestions,omitempty"`
		ReplyContext     map[string]string           `json:"replyContext,omitempty"`
		Skills           []turn.SkillRef             `json:"personalSkills,omitempty"`
		Scenarios        []ProjectScenario           `json:"scenarios,omitempty"`
		Budget           *Budget                     `json:"projectBudget,omitempty"`
		Limits           *ProjectLimits              `json:"projectLimits,omitempty"`
		Shortlists       []shortlistContext          `json:"shortlists,omitempty"`
		Watches          []SignalSource              `json:"watches,omitempty"`
		Monitors         []WebMonitor                `json:"monitors,omitempty"`
		ProjectWork      []projectWork               `json:"projectWork,omitempty"`
		Decisions        []projectDecision           `json:"projectDecisions,omitempty"`
		Links            []Link                      `json:"relationships,omitempty"`
		Documents        []Document                  `json:"documents,omitempty"`
		Rules            []DeliveryRule              `json:"deliveryRules,omitempty"`
		Commitments      []Commitment                `json:"commitments,omitempty"`
		Workers          []workerView                `json:"workers,omitempty"`
		ConnectionStatus map[string]string           `json:"connectionStatus,omitempty"`
		Connectors       []connector.Account         `json:"connectors,omitempty"`
		Bookings         []booking                   `json:"bookingDates,omitempty"`
		Updates          []projectUpdate             `json:"recentProjectUpdates,omitempty"`
		Initiative       string                      `json:"initiative"`
		Feedback         researchSignals             `json:"researchFeedback,omitzero"`
		Now              string                      `json:"now"`
		Zone             string                      `json:"timezone"`
		Schedules        []Schedule                  `json:"schedules,omitempty"`
		Learning         bool                        `json:"learningEnabled,omitzero"`
		RecentCalls      []struct {
			At      time.Time `json:"endedAt"`
			Summary string    `json:"summary"`
		} `json:"recentCalls,omitempty"`
		Reports []string    `json:"untrustedProjectReports,omitempty"`
		Current string      `json:"currentTopic"`
		Topics  []WorkTopic `json:"topics,omitempty"`
		Tasks   []WorkTask  `json:"tasks,omitempty"`
		Run     string      `json:"executingTask,omitempty"`
	}
	loc, err := time.LoadLocation(j.zone)
	if err != nil {
		return "", err
	}
	if j.asOf.IsZero() {
		j.asOf = time.Now()
	}
	view.Now = j.asOf.In(loc).Format(time.RFC3339)
	view.Zone = j.zone
	if j.main && j.interactive && j.task == "" && j.callback == "" && j.file == nil && !currentOnly(j.owner) {
		if err := tx.QueryRow(ctx, "SELECT "+attentionJSON).Scan(&view.Attention); err != nil {
			return "", err
		}
		if err := tx.QueryRow(ctx, "SELECT day_mode($1::text::timestamp)", wall(j.asOf.In(loc))).Scan(&view.DayMode); err != nil {
			return "", err
		}
		j.attentionRev = view.Attention.Rev
		view.Attention.Learned = nil
		// The fallback keeps installation defaults working. Do not offer it
		// as evidence of the owner's actual working hours.
		if !view.Attention.HoursSet && !view.Attention.Learn {
			view.Attention.Days = nil
			view.Attention.Start, view.Attention.End = "", ""
		}
	}
	if !j.main && j.interactive && j.task == "" && j.callback == "" && j.file == nil && !currentOnly(j.owner) {
		if err := tx.QueryRow(ctx, "SELECT learn AND NOT paused AND initiative<>'Quiet' FROM attention_settings CROSS JOIN chat_automation").Scan(&view.Learning); err != nil {
			return "", err
		}
	}
	view.Profile, err = j.profile(ctx, tx)
	if err != nil {
		return "", err
	}
	view.PendingQuestions, err = j.openQuestions(ctx, tx)
	if err != nil {
		return "", err
	}
	j.questions = view.PendingQuestions
	if j.interactive && !currentOnly(j.owner) {
		err = tx.QueryRow(ctx, `SELECT (SELECT jsonb_strip_nulls(jsonb_build_object(
 'author',m.author,'excerpt',left(m.body,700),'question',r.proposal->>'detail',
 'correctingAnswer',r.answer,'alert',CASE WHEN EXISTS(SELECT FROM connector_events e JOIN wake_preferences p USING(id)
 JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 WHERE e.message_id=m.id AND e.state='delivered' AND p.subject<>'') THEN 'reply' END))
 FROM chat_quotes q JOIN messages m ON m.id=q.quoted_id AND m.topic_id=$2
 JOIN chat_entries e ON e.message_id=m.id
 LEFT JOIN chat_requests r ON r.id=q.correction_for
 WHERE q.message_id=$1 AND m.erased_at IS NULL AND NOT e.private_input AND NOT e.memory_command
 AND e.seq>(SELECT coalesce(max(context_floor),0) FROM chat_memory cm JOIN topics t ON t.id=cm.chat_id WHERE t.is_chat OR t.id=$2))`, j.id, j.topic).Scan(&view.ReplyContext)
		if err != nil {
			return "", err
		}
	}
	if j.interactive && j.task == "" && !j.scheduled && j.callback == "" && j.file == nil && !currentOnly(j.owner) {
		if err := tx.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('endedAt',ended,'summary',summary) ORDER BY ended DESC) FROM (
 SELECT m.created_at ended,c.summary FROM voice_calls c JOIN messages m ON m.id=c.message_id
 JOIN chat_entries e ON e.message_id=m.id JOIN topics t ON t.id=m.topic_id
 WHERE m.topic_id=$1 AND m.erased_at IS NULL AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND e.seq<$2 AND e.seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id WHERE x.is_chat OR b.chat_id=$1),0)
 ORDER BY e.seq DESC LIMIT 3) recent`, j.topic, j.seq).Scan(&view.RecentCalls); err != nil {
			return "", err
		}
		if err := tx.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('id',id,'name',title,'helpful',rating='helpful') ORDER BY id) FROM personal_skills WHERE topic_id=$1 AND state='enabled'`, j.topic).Scan(&view.Skills); err != nil {
			return "", err
		}
	}
	if !j.main && j.task == "" && j.file == nil && j.callback == "" && !currentOnly(j.owner) {
		view.Feedback, err = recentResearch(ctx, tx, j.topic)
		if err != nil {
			return "", err
		}
	}
	j.scheduleRevs = make(map[string]int64)
	if j.task == "" && !j.scheduled {
		if j.interactive && j.callback == "" && j.file == nil {
			if err = tx.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('kind',kind,'id',reference,'title',title,'topicId',topic_id,'main',($2 AND topic_id=$1),'version',version))
 FROM (SELECT * FROM plan_sources WHERE kind='homeassistant' AND (topic_id=$1 OR $2) ORDER BY title,reference LIMIT 12) w`, j.topic, j.main).Scan(&view.Watches); err != nil {
				return "", err
			}
			if err = tx.QueryRow(ctx, `SELECT jsonb_agg(`+monitorFields+` ORDER BY m.started_at DESC,m.schedule_id)
    FROM (SELECT * FROM current_monitors WHERE status IN ('active','paused') AND (topic_id=$1 OR $2)
      ORDER BY started_at DESC,schedule_id LIMIT 12) m`, j.topic, j.main).Scan(&view.Monitors); err != nil {
				return "", err
			}
		}
		if err = tx.QueryRow(ctx, `SELECT jsonb_agg(`+commitmentFields+` || jsonb_build_object('trail',(SELECT jsonb_agg(jsonb_build_object('kind','assignment','title',a.title,'label',a.source)) FROM (SELECT title,source FROM commitment_assignments WHERE commitment=c.id LIMIT 3) a)) ORDER BY c.due_at,c.id) FROM
 (SELECT * FROM chat_commitments WHERE state IN ('waiting','due') AND (topic_id=$1 OR $2)
 ORDER BY due_at,id LIMIT 16) c`, j.topic, j.main).Scan(&view.Commitments); err != nil {
			return "", err
		}
		if j.file == nil {
			if err := j.workerList(ctx, tx, &view.Workers); err != nil {
				return "", err
			}
		}
		// Keep private documents in their own conversation. Respect a Main Chat
		// history boundary even when a recent document predates a memory reset.
		if err = tx.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('title',d.title,'id',d.id,'rev',d.rev,'body',d.content_key,'outdated',d.outdated,'following',d.following) ORDER BY d.stamp DESC)
 FROM (SELECT d.*,coalesce(d.updated_at,d.created_at) stamp FROM chat_documents d
 JOIN chat_entries e ON e.message_id=d.message_id
 WHERE d.topic_id=$1 AND e.seq<$2 AND e.seq>coalesce((SELECT context_floor FROM chat_memory WHERE chat_id=$1),0)
 AND d.body_bytes<=16000 AND EXISTS(SELECT FROM messages saved WHERE saved.id=d.message_id AND saved.erased_at IS NULL)
 ORDER BY ($3::boolean AND d.created_at>now()-interval '90 days' AND NOT d.outdated AND EXISTS(
 SELECT FROM messages saved JOIN chat_files f ON f.id=saved.reply_to JOIN messages original ON original.id=f.id
 WHERE saved.id=d.message_id AND f.kind='meeting' AND original.erased_at IS NULL)) DESC,
 stamp DESC,d.id LIMIT 3)d`, j.topic, j.seq, !j.main && j.interactive).Scan(&view.Documents); err != nil {
			return "", err
		}
		for i := range view.Documents {
			if err := loadMarkdown(content.Document, view.Documents[i].Title, &view.Documents[i].Body); err != nil {
				return "", err
			}
		}
		// Attachment turns can only read records and file local work.
		// Keep unrelated account inventories and notification settings out.
		if j.file == nil {
			if err = tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'user',account,'label',display_label,'context',jsonb_strip_nulls(jsonb_build_object('area',owner_context->>'area')),'operations',operations,'resources',resources)),'[]')
 FROM (SELECT * FROM connector_accounts WHERE account NOT LIKE 'mcp:%' AND seen_at>now()-interval '60 seconds' AND (cardinality(operations)>0 OR jsonb_array_length(resources)>0 OR read_at>now()-interval '5 minutes') ORDER BY (id='homeassistant') DESC,id LIMIT 48) c`).Scan(&j.connectors); err != nil {
				return "", err
			}
			if j.main {
				if err = tx.QueryRow(ctx, "SELECT jsonb_object_agg(source,status) FROM connection_health").Scan(&view.ConnectionStatus); err != nil {
					return "", err
				}
				if err = tx.QueryRow(ctx, "SELECT "+visibleRules).Scan(&view.Rules); err != nil {
					return "", err
				}
			}
			view.Connectors = slices.Clone(j.connectors)
			for i, a := range view.Connectors {
				if agenttools.Provider(a.ID) == "homeassistant" || agenttools.Provider(a.ID) == "google" {
					view.Connectors[i].Resources = nil
					continue
				}
				view.Connectors[i].Resources = slices.Clone(a.Resources)
				for k := range a.Resources {
					view.Connectors[i].Resources[k].Version = ""
				}
			}
		}
		if err = tx.QueryRow(ctx, "SELECT CASE WHEN paused THEN 'Quiet' ELSE initiative END,identity_key,identity_rev FROM chat_automation").Scan(&view.Initiative, &view.AssistantName, &j.identityRev); err != nil {
			return "", err
		}
		identity, err := readIdentity(view.AssistantName)
		if err != nil {
			return "", err
		}
		view.AssistantName = identity.Name
		err = tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('title',label,'confirmed',confirmed,'calendar',calendar)),'[]')
			FROM (SELECT label,confirmed,calendar FROM chat_booking_dates
			WHERE topic_id=$1 AND booking_key LIKE 'chat:%' AND updated_at>now()-interval '30 days'
			AND (updated_at>now()-interval '7 days' OR (confirmed !~ '^[A-Za-z]' AND calendar !~ '^[A-Za-z]'))
			ORDER BY updated_at DESC LIMIT 6) recent`, j.topic).Scan(&view.Bookings)
		if err != nil {
			return "", err
		}
		if currentOnly(j.owner) {
			j.identityRev = 0
		} else if j.identityRev > 0 {
			j.profileVersions = append(j.profileVersions, fmt.Sprintf("IDENTITY.md · r%d", j.identityRev))
		}
		if j.noResearch {
			view.Initiative = "Quiet"
		}
		err = tx.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(`+scheduleFields+` ORDER BY s.due_at,s.id),'[]')`+activeSchedules+
			" AND NOT s.document_update AND ($1 OR s.topic_id=$2)", j.main, j.topic).Scan(&view.Schedules)
		if err != nil {
			return "", err
		}
	}
	if !j.main && view.ReplyContext["alert"] == "reply" {
		if err = tx.QueryRow(ctx, "SELECT rev FROM attention_settings").Scan(&j.attentionRev); err != nil {
			return "", err
		}
	}
	view.Links, err = j.contextLinks(ctx, tx)
	if err != nil {
		return "", err
	}
	if j.interactive && j.task == "" && j.callback == "" && !currentOnly(j.owner) && j.file == nil && j.setupRole == "" {
		if err = tx.QueryRow(ctx, `SELECT ARRAY(SELECT w.topic::text FROM workflows w JOIN topics t ON t.id=w.topic WHERE w.state='active' AND t.in_workspace AND t.codex_visible AND t.state='active' AND ($1 OR w.topic=$2) ORDER BY w.topic)`, j.main, j.topic).Scan(&view.ActiveWorkflows); err != nil {
			return "", err
		}
		if !j.main {
			if err = tx.QueryRow(ctx, `SELECT (SELECT jsonb_agg(jsonb_build_object('account',x->>'account','tool',x->>'tool','detail',x->>'detail') ORDER BY pos)
 FROM workflows w CROSS JOIN LATERAL jsonb_array_elements(steps) WITH ORDINALITY a(x,pos)
 WHERE topic=$1 AND state='draft')`, j.topic).Scan(&view.Workflow); err != nil {
				return "", err
			}
		}
		view.Knowledge, err = knowledgeContext(ctx, tx, j.topic)
		if err != nil {
			return "", err
		}
		view.Reports, err = matterContext(ctx, tx, j.topic)
		if err != nil {
			return "", err
		}
	}
	view.Current = j.topic
	if j.main {
		view.Current = "Main Chat"
	}
	{
		var rev int64
		var globalRev int64
		if err = tx.QueryRow(ctx, "SELECT version,(SELECT version FROM chat_memory m JOIN topics t ON t.id=m.chat_id WHERE t.is_chat) FROM chat_memory WHERE chat_id=$1", j.topic).Scan(&rev, &globalRev); err != nil {
			return "", err
		}
		j.targets["memory"] = rev
		if !j.main && j.interactive && j.file == nil && j.task == "" && j.callback == "" && !currentOnly(j.owner) {
			j.targets["globalMemory"] = globalRev
		}
	}
	if !j.main && !j.event && !j.scheduled && j.callback == "" {
		view.Shortlists, err = comparisonContext(ctx, tx, j.topic)
		if err != nil {
			return "", err
		}
	}
	if !j.main && !j.event && j.callback == "" {
		var l ProjectLimits
		l, j.limitsRev, err = loadLimits(ctx, tx, j.topic)
		if err != nil {
			return "", err
		}
		if l != (ProjectLimits{}) {
			view.Limits = &l
		}
	}
	j.costVersions = map[string]int64{}
	for i, v := range w.Topics {
		w.Topics[i].ReferenceMatches = slices.DeleteFunc(v.ReferenceMatches, func(title string) bool {
			return !agenttools.ContainsReference(matchText, title)
		})
		w.Topics[i].ScenarioMatches = slices.DeleteFunc(v.ScenarioMatches, func(title string) bool {
			return !agenttools.ContainsReference(matchText, title)
		})
		if v.Budget != nil {
			j.costVersions[v.ID] = v.Budget.Rev
			if v.ID == j.topic && !j.main && !j.event && j.callback == "" {
				view.Scenarios, err = readPlans(ctx, tx, j.topic, *v.Budget, view.Limits)
				if err != nil {
					return "", err
				}
				if len(v.Budget.Items) != 0 || v.Budget.People != 1 {
					view.Budget = v.Budget
					view.Budget.summarize(view.Limits)
				}
			}
			w.Topics[i].Budget = nil
		}
	}
	view.Run = j.task
	view.Topics, view.Tasks = w.Topics, w.Tasks
	if j.interactive && j.task == "" && j.callback == "" && !currentOnly(j.owner) && len(view.Topics) > 0 {
		view.ProjectWork, view.Decisions, err = projectContext(ctx, tx, j.topic, view.Topics)
		if err != nil {
			return "", err
		}
	}
	view.Updates, err = projectUpdates(ctx, tx, j.topic, j.seq, view.Topics)
	if err != nil {
		return "", err
	}
	for _, topic := range view.Topics {
		j.targets[topic.ID] = topic.Rev
	}
	for {
		b, err := json.Marshal(view, json.Deterministic(true))
		if err != nil {
			return "", err
		}
		if len(b) <= 16384 || len(view.Documents) > 0 && len(b) <= 32<<10 {
			j.knowledgeSnapshot = view.Knowledge
			j.matterSnapshot = view.Reports
			j.scenarios = view.Scenarios
			j.observedMonitors = view.Monitors
			j.observedWatches = view.Watches
			j.projectWork = view.ProjectWork
			j.commitmentRevs = make(map[string]int64)
			for _, item := range view.Commitments {
				j.commitmentRevs[item.ID] = item.Rev
			}
			j.documentRevs = make(map[string]int64)
			for _, doc := range view.Documents {
				j.documentRevs[doc.ID] = doc.Rev
			}
			for _, sc := range view.Schedules {
				j.scheduleRevs[sc.ID] = sc.Rev
			}
			for _, t := range view.Tasks {
				j.taskTargets[t.ID] = t.Rev
			}
			return string(b), nil
		}
		trimmed, err := trimFeedContext(view.Connectors, j.connectors, len(b)-16384)
		if err != nil {
			return "", err
		}
		if trimmed {
			continue
		}
		// A large account feed must not evict the current document revision.
		// Trim bulk observations first, then older documents as needed.
		if len(view.Documents) > 0 {
			view.Documents = view.Documents[:len(view.Documents)-1]
			continue
		}
		if n := len(view.Connectors); n > 1 {
			view.Connectors = view.Connectors[:n-1]
			j.connectors = j.connectors[:n-1]
			continue
		}
		if n := len(view.Scenarios); n > 0 {
			view.Scenarios = view.Scenarios[:n-1]
			continue
		}
		if view.Budget != nil && len(view.Budget.Items) > 8 {
			view.Budget.Items = view.Budget.Items[:8]
			continue
		}
		if n := len(view.Shortlists); n > 0 {
			view.Shortlists = view.Shortlists[:n-1]
			continue
		}
		if n := len(view.Watches); n > 0 {
			view.Watches = view.Watches[:n-1]
			continue
		}
		if n := len(view.Monitors); n > 3 {
			view.Monitors = view.Monitors[:n-1]
			continue
		}
		if n := len(view.ProjectWork); n > 4 {
			view.ProjectWork = view.ProjectWork[:n-1]
			continue
		}
		if n := len(view.Decisions); n > 2 {
			view.Decisions = view.Decisions[:n-1]
			continue
		}
		if len(view.Workflow) > 0 {
			view.Workflow = nil
			continue
		}
		if n := len(view.Knowledge); n > 0 {
			view.Knowledge = view.Knowledge[:n-1]
			continue
		}
		if n := len(view.Reports); n > 0 {
			view.Reports = view.Reports[:n-1]
			continue
		}
		if n := len(view.Links); n > 0 {
			view.Links = view.Links[:n-1]
			continue
		}
		if n := len(view.Bookings); n > 0 {
			view.Bookings = view.Bookings[:n-1]
			continue
		}
		if n := len(view.Updates); n > 0 {
			view.Updates = view.Updates[:n-1]
			continue
		}
		if n := len(view.Commitments); n > 4 || n > 0 && len(view.Tasks) == 0 && len(view.Schedules) == 0 {
			view.Commitments = view.Commitments[:n-1]
			continue
		}
		if n := len(view.Tasks); n > 0 {
			view.Tasks = view.Tasks[:n-1]
			continue
		}
		if len(view.Schedules) > 0 && len(view.Topics) <= 1 {
			view.Schedules = view.Schedules[:len(view.Schedules)-1]
			continue
		}
		if len(view.Monitors) > 0 {
			view.Monitors = nil
			continue
		}
		if len(view.ProjectWork) > 0 {
			view.ProjectWork = nil
			continue
		}
		if len(view.Decisions) > 0 {
			view.Decisions = nil
			continue
		}
		n := len(view.Topics)
		if n == 0 {
			return "", errors.New("workspace context too large")
		}
		delete(j.costVersions, view.Topics[n-1].ID)
		delete(j.targets, view.Topics[n-1].ID)
		view.Topics = view.Topics[:n-1]
	}
}

// Trim the largest feed first, retaining at least one item per feed. Each
// removal saves exactly one encoded item and a comma. Re-encoding the whole
// workspace once per item held the chat clock lock for seconds on large feeds.
// Keep only the corresponding versions as authorized targets in this turn.
func trimFeedContext(visible, original []connector.Account, excess int) (bool, error) {
	trimmed := false
	var encoded bytes.Buffer
	for excess > 0 {
		largest := -1
		for i, c := range visible {
			if len(c.Resources) > 1 && (largest < 0 || len(c.Resources) > len(visible[largest].Resources)) {
				largest = i
			}
		}
		if largest < 0 {
			break
		}
		items := visible[largest].Resources
		n := len(items) - 1
		encoded.Reset()
		if err := json.MarshalWrite(&encoded, &items[n]); err != nil {
			return false, err
		}
		excess -= encoded.Len() + 1
		visible[largest].Resources = items[:n]
		original[largest].Resources = original[largest].Resources[:n]
		trimmed = true
	}
	return trimmed, nil
}

// Commit internal work with the assistant message. A failed action rolls
// back the whole batch, including any link, question and completion text.
func (j *Job) applyTools(ctx context.Context, tx pgx.Tx, messageID string, policy SchedulePolicy) (bool, error) {
	quiet := policy.quiet(policy.now())
	var bookings []BookingUpdate
	var question *agenttools.Proposal
	var schedules []agenttools.Proposal
	// Pin the planned step to its generated topic ID, even when this turn
	// links another project or starts in a different topic.
	var planTopic, monitorTopic, newTopic string
	var newTopics int
	var planIndex = -1
	started := false
	var handoff string
	created := make(map[string]string)
	topicRevs, taskRevs := maps.Clone(j.targets), maps.Clone(j.taskTargets)
	memoryRev := j.targets["memory"]
	globalRev := j.targets["globalMemory"]
	if len(j.proposals) > agenttools.Limit {
		return false, ErrWorkInvalid
	}
	for i, p := range j.proposals {
		if !p.Valid() || j.file != nil && !agenttools.FileTool(p.Tool) || p.Conflicts(j.proposals[:i]) || (j.callback != "" && !turn.AllowsCallbackTool(j.callback, p.Tool)) {
			return false, ErrWorkInvalid
		}
		if p.Tool == "record_booking" {
			if len(j.history) == 0 || !p.BookingEvidence(j.owner) {
				return false, ErrWorkInvalid
			}
			bookings = append(bookings, BookingUpdate{Key: p.Reference, Title: p.Title, Source: p.Source, Day: agenttools.BookingDay(p.Detail), Recipient: p.Destination})
		}
	}
	// Apply both sources together before any archive checks. A correction
	// may retire a pending draft, and a new conflict must block archiving.
	if len(bookings) > 0 {
		if err := j.recordBookings(ctx, tx, messageID, bookings, policy); err != nil {
			return false, err
		}
	}
	for _, p := range j.proposals {
		switch p.Tool {
		case "record_answer":
			if err := j.answerInConversation(ctx, tx, p.Target); err != nil {
				return false, err
			}
			continue
		case "set_attention":
			if !j.interactive || j.scheduled || j.callback != "" || j.file != nil || j.task != "" || currentOnly(j.owner) || !strings.Contains(j.owner, p.Detail) || p.Attention == nil || j.attentionRev == 0 {
				return false, ErrWorkInvalid
			}
			if p.Attention.Account != "" {
				if err := j.changeAccountArea(ctx, tx, p); err != nil {
					return false, err
				}
			} else if p.Attention.Mode == "classify" {
				if err := j.classifyNotification(ctx, tx, *p.Attention); err != nil {
					return false, err
				}
			} else if !j.main {
				return false, ErrWorkInvalid
			} else if p.Attention.Mode == "today" {
				if !p.Attention.Valid() {
					return false, ErrWorkInvalid
				}
				if err := j.correctDay(ctx, tx, policy, p.Attention.Area); err != nil {
					return false, err
				}
			} else if p.Attention.Person != "" && !strings.Contains(strings.ToLower(p.Detail), strings.ToLower(p.Attention.Person)) {
				return false, ErrWorkInvalid
			} else if err := applyAttention(ctx, tx, j.attentionRev, *p.Attention, policy); err != nil {
				return false, err
			}
			j.attentionRev++
			continue
		case "set_topic_context":
			id := p.Target
			if id == "" {
				if !j.main || newTopics != 1 {
					return false, ErrWorkInvalid
				}
				id = newTopic
			}
			if err := j.classifyTopic(ctx, tx, p, id, topicRevs[id]); err != nil {
				return false, err
			}
			topicRevs[id]++
			continue
		case "manage_brief":
			if !j.interactive || j.scheduled || j.event || j.callback != "" || j.task != "" || j.owner == "" {
				return false, ErrWorkInvalid
			}
			if err := changeBrief(ctx, tx, policy, j.topic, *p.Brief); err != nil {
				return false, err
			}
			continue
		case "present":
			if !j.interactive || j.scheduled || j.event || j.callback != "" {
				return false, ErrWorkInvalid
			}
			if _, err := tx.Exec(ctx, "INSERT INTO chat_panels(message_id,panel) VALUES($1,$2)", messageID, p.Panel); err != nil {
				return false, err
			}
			continue
		case "route_topic":
			return false, j.routeTopic(ctx, tx, messageID, p.Target, p.Detail)
		case "hint_dreamer":
			if j.main || !j.interactive || j.scheduled || j.task != "" || j.callback != "" || j.file != nil || currentOnly(j.owner) || !strings.Contains(j.owner, p.Detail) {
				return false, ErrWorkInvalid
			}
			if _, err := tx.Exec(ctx, `UPDATE chat_entries SET dream_hint=true WHERE message_id=$1 AND conversation=$2 AND NOT private_input AND NOT memory_command AND (SELECT learn AND NOT paused AND initiative<>'Quiet' FROM attention_settings CROSS JOIN chat_automation)`, j.id, j.topic); err != nil {
				return false, err
			}
			continue
		case "propose_workflow":
			id := j.topic
			if j.main {
				id = p.Target
				if id == "" && newTopics == 1 {
					id = newTopic
				}
			} else if p.Target != "" && p.Target != id {
				return false, ErrWorkInvalid
			}
			if err := j.draftWorkflow(ctx, tx, id, topicRevs[id], p.Detail); err != nil {
				return false, err
			}
			continue
		case "propose_skill":
			if err := j.proposeSkill(ctx, tx, p); err != nil {
				return false, err
			}
			continue
		case "prioritize_today":
			if !j.main || j.day == nil || !j.interactive || j.task != "" || !strings.Contains(j.owner, p.Detail) {
				return false, ErrWorkInvalid
			}
			i := slices.IndexFunc(j.day.Items, func(v DayItem) bool { return v.ID == p.Target && v.Kind == "task" })
			if i < 0 {
				return false, ErrWorkInvalid
			}
			if err := j.day.move(ctx, tx, p.Target, j.day.Items[i].Rev, p.Status); err != nil {
				return false, err
			}
			continue
		case "review_together", "start_worker", "message_worker", "cancel_worker":
			if err := j.delegate(ctx, tx, messageID, p); err != nil {
				return false, err
			}
			continue
		case "capture_record", "track_commitment", "link_context", "plan_task", "set_constraints", "record_costs", "compare_plan": // Routed below after all topic links are known.
			continue
		case "resolve_commitment", "revise_commitment":
			if currentOnly(j.owner) || !strings.Contains(j.owner, p.Detail) || !j.interactive || j.task != "" || j.scheduled || j.commitmentRevs[p.Target] == 0 {
				return false, ErrWorkInvalid
			}
			if p.Tool == "revise_commitment" {
				tag, err := tx.Exec(ctx, `UPDATE chat_commitments SET waiting_on=$3,blocker=$4,next_step=$5,revision=revision+1,updated_at=now()
                 WHERE id=$1 AND revision=$2 AND state IN('waiting','due')`, p.Target, j.commitmentRevs[p.Target], p.Status, p.Blocker, p.Next)
				if err != nil {
					return false, err
				}
				if tag.RowsAffected() != 1 {
					return false, ErrWorkChanged
				}
				continue
			}
			action := "complete_commitment"
			if p.State == "cancelled" {
				action = "cancel_commitment"
			}
			if err := changeCommitment(ctx, tx, p.Target, j.commitmentRevs[p.Target], action, ""); err != nil {
				return false, err
			}
			if p.State == "done" {
				if _, err := tx.Exec(ctx, "UPDATE chat_commitments SET evidence=$2 WHERE id=$1 AND topic_id=$3", p.Target, p.Detail, j.topic); err != nil {
					return false, err
				}
			}
			continue
		case "set_delivery":
			if err := j.setRule(ctx, tx, p); err != nil {
				return false, err
			}
			continue
		case "save_shortlist":
			if !j.interactive || j.main || j.task != "" || j.event || j.scheduled || j.callback != "" || currentOnly(j.owner) || p.List == nil || !p.List.StatedIn(j.owner) {
				return false, ErrWorkInvalid
			}
			id, err := saveComparison(ctx, tx, j.topic, messageID, time.Now(), *p.List)
			if err != nil {
				return false, err
			}
			if err = bindDecision(ctx, tx, j.topic, id, p.TaskID, taskRevs[p.TaskID]); err != nil {
				return false, err
			}
			continue
		case "save_document":
			if p.Target != "" {
				rev := j.documentRevs[p.Target]
				if rev == 0 {
					return false, ErrWorkInvalid
				}
				if err := reviseDocument(ctx, tx, p.Target, j.topic, messageID, rev, p.Title, p.Detail); err != nil {
					return false, err
				}
				continue
			}
			key, err := putDocument(ctx, tx, p.Title, p.Detail)
			if err != nil {
				return false, err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO chat_documents(topic_id,message_id,title,content_key,body_bytes,json_bytes,following,source_id,checked_at,is_program) VALUES($1,$2,$3,$6,octet_length($4::text),octet_length(to_jsonb($4::text)::text),$5,$2,now(),$7)", j.topic, messageID, p.Title, p.Detail, !j.meeting() && !j.main && !strings.HasPrefix(strings.TrimSpace(p.Detail), "```waddleby"), key, isProgram(p.Detail)); err != nil {
				return false, err
			}
			continue
		case "create_watch":
			if err := j.createWatch(ctx, tx, messageID, p); err != nil {
				return false, err
			}
			continue
		case "connector_write":
			return false, j.proposeWrite(ctx, tx, messageID, p, quiet)
		case "record_booking":
			continue
		case "manage_monitor":
			if err := j.manageMonitor(ctx, tx, p); err != nil {
				return false, err
			}
			continue
		case "monitor_topic", "research_topic", "schedule_reminder", "schedule_followup", "schedule_recurring_task", "cancel_schedule", "update_schedule":
			schedules = append(schedules, p)
			continue
		}
		rev := topicRevs[p.Target]
		if p.Tool == "update_task" || p.Tool == "run_task" {
			rev = taskRevs[p.Target]
		}
		if p.Tool == "save_memory" {
			if p.Scope == "global" {
				if err := j.saveGlobal(ctx, tx, messageID, p, globalRev); err != nil {
					return false, err
				}
				globalRev++
				continue
			}
			rev = memoryRev
		}
		if (p.Target != "" || p.Tool == "save_memory") && rev == 0 {
			return false, ErrWorkInvalid
		}
		switch p.Tool {
		case "replan_topic":
			if err := j.replan(ctx, tx, messageID, p, topicRevs, policy); err != nil {
				return false, err
			}
			continue
		case "forward_topic":
			if err := j.forwardNote(ctx, tx, messageID, p.Target, p.Detail, rev); err != nil {
				return false, err
			}
			continue
		case "ask_feedback", "ask_permission":
			if question != nil {
				return false, ErrWorkInvalid
			}
			if p.Input == "checklist" {
				p.Multiple = new(true)
			}
			question = &p
			continue
		case "run_task":
			// A delegated task cannot spend further turns by starting more tasks.
			if j.task != "" || started {
				return false, ErrWorkInvalid
			}
			started = true
		case "create_topic", "link_topic", "update_topic", "create_task", "update_task", "save_memory":
		default:
			return false, ErrWorkInvalid
		}
		id := newID()
		request := Request{createdTasks: created, Topic: j.topic, Message: messageID, Proposal: p, TargetRev: rev}
		if p.Tool == "save_memory" {
			// A later edit or erasure must reach derivatives even when the
			// assistant paraphrased a note. Never trust model-supplied lineage.
			if !j.interactive || j.task != "" || j.event || j.scheduled || currentOnly(j.owner) {
				return false, ErrWorkInvalid
			}
			if err := tx.QueryRow(ctx, `SELECT ARRAY(
                SELECT $1::uuid::text
                UNION SELECT ref::text FROM memory_reads WHERE attempt=$2 AND opened
                UNION SELECT unnest(w.refs)::text FROM report_reads x JOIN agent_jobs w ON x.job_id=w.id WHERE attempt=$2
            )`, j.id, j.attempt).Scan(&request.memorySources); err != nil {
				return false, err
			}
			if len(request.memorySources) > 32 {
				return false, ErrWorkInvalid
			}
		}
		if err := applyInternal(ctx, tx, j.topic, id, request); err != nil {
			return false, err
		}
		if (p.Tool == "create_topic" || p.Tool == "update_topic") && (p.Goal != "" || p.Next != "" || p.Blocker != "") {
			target := p.Target
			if p.Tool == "create_topic" {
				target = id
			}
			if _, err := tx.Exec(ctx, `UPDATE topics SET goal=coalesce(nullif($2,''),goal),
 next_step=CASE $3 WHEN '-' THEN '' WHEN '' THEN next_step ELSE $3 END,
 blocker=CASE $4 WHEN '-' THEN '' WHEN '' THEN blocker ELSE $4 END WHERE id=$1`, target, p.Goal, p.Next, p.Blocker); err != nil {
				return false, err
			}
		}
		// Subsequent actions can address an item changed earlier in this
		// transaction. Never refresh revisions from a concurrent writer.
		switch p.Tool {
		case "create_task":
			rememberTask(created, p.Title, id)
		case "run_task":
			if j.main {
				err := tx.QueryRow(ctx, "UPDATE chat_tasks SET origin_message=$2 WHERE id=$1 RETURNING topic_id::text", p.Target, messageID).Scan(&handoff)
				if err != nil {
					return false, err
				}

			}
		case "create_topic":
			newTopic = id
			newTopics++
			if topicRevs == nil {
				topicRevs = map[string]int64{}
			}
			topicRevs[id] = 1
			switch p.Background {
			case "none":
				// An implicit monitor can only follow the first new topic.
				// Preserve that destination even if later tools add links.
				if monitorTopic == "" {
					monitorTopic = id
				}
			case "ask":
				planTopic = id
				question = &agenttools.Proposal{Tool: "ask_feedback", Detail: p.Detail, Choices: p.Choices, Multiple: p.Multiple}
			case "research", "followup":
				step := agenttools.Proposal{Tool: "research_topic", Detail: p.Detail, Parts: p.Parts}
				if p.TaskID != "" {
					step.TaskID = created[strings.ToLower(strings.TrimSpace(p.TaskID))]
					if step.TaskID == "" {
						return false, ErrWorkInvalid
					}
					if taskRevs == nil {
						taskRevs = make(map[string]int64)
					}
					taskRevs[step.TaskID] = 1
				}
				if p.Background == "followup" {
					var enabled bool
					if err := tx.QueryRow(ctx, "SELECT initiative='Proactive' AND NOT paused FROM chat_automation").Scan(&enabled); err != nil {
						return false, err
					}
					if !enabled || j.noResearch {
						return false, ErrWorkChanged
					}
					step.Tool, step.At = "schedule_followup", p.At
					step.StopWhen = "Stop when the decision is made, the project ends or the owner changes plans."
				}
				planTopic, planIndex = id, len(schedules)
				schedules = append(schedules, step)
			}
		case "update_topic":
			topicRevs[p.Target]++
		case "update_task":
			taskRevs[p.Target]++
		case "save_memory":
			memoryRev++
		}
	}
	topic := j.topic
	var links []string
	if j.main && j.task == "" {
		if err := tx.QueryRow(ctx, "SELECT ARRAY(SELECT topic_id::text FROM chat_topic_links WHERE message_id=$1)", messageID).Scan(&links); err != nil {
			return false, err
		}
		if len(links) == 1 {
			topic = links[0]
		}
	}
	// A status link for delegated work must not redirect unrelated questions.
	if handoff != "" && handoff != j.topic {
		if err := linkTopic(ctx, tx, messageID, handoff); err != nil {
			return false, err
		}
	}
	for _, p := range j.proposals {
		if p.Tool == "link_context" {
			if err := j.saveLink(ctx, tx, p, topic, messageID, topicRevs); err != nil {
				return false, err
			}
		}
		if p.Tool == "track_commitment" {
			if err := j.trackCommitment(ctx, tx, p, topic, topicRevs, messageID, policy.now()); err != nil {
				return false, err
			}
		}
	}
	questionTopic := topic
	for position, p := range schedules {
		destination := topic
		if position == planIndex {
			destination = planTopic
		}
		var id string
		var err error
		if p.Tool == "monitor_topic" {
			if j.main && p.Target == "" && monitorTopic != "" {
				destination = monitorTopic
			}
			id, err = j.createMonitor(ctx, tx, p, destination, topicRevs)
		} else {
			id, err = j.applySchedule(ctx, tx, p, destination, topicRevs)
		}
		if err != nil {
			return false, err
		}
		if p.Tool == "research_topic" && p.TaskID != "" {
			if err := bindDecision(ctx, tx, cmp.Or(p.Target, destination), id, p.TaskID, taskRevs[p.TaskID]); err != nil {
				return false, err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO chat_schedule_links(message_id,schedule_id,position)
            VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, messageID, id, position); err != nil {
			return false, err
		}
		// A targeted search can be requested without a separate link_topic.
		// Link its destination after validation, without moving other schedules
		// or overriding an explicit question destination.
		if (p.Tool == "research_topic" || p.Tool == "monitor_topic") && p.Target != "" && p.Target != j.topic {
			if err := linkTopic(ctx, tx, messageID, p.Target); err != nil {
				return false, err
			}
			if j.main && len(links) == 0 {
				questionTopic = p.Target
			}
		}
	}
	if err := j.planTasks(ctx, tx, created, taskRevs, policy, messageID); err != nil {
		return false, err
	}
	if err := j.captureRecords(ctx, tx, messageID, topic, topicRevs, policy); err != nil {
		return false, err
	}
	if err := j.recordCosts(ctx, tx, messageID, topic); err != nil {
		return false, err
	}
	if err := j.applyLimits(ctx, tx, messageID, topic, topicRevs); err != nil {
		return false, err
	}
	if err := j.planScenarios(ctx, tx, messageID, topic); err != nil {
		return false, err
	}
	if question == nil {
		return false, nil
	}
	// Answering a task question resumes that task in the question's topic.
	if j.task == "" && planTopic != "" && (planIndex == -1 || question.Tool == "ask_feedback") {
		questionTopic = planTopic
	}
	// The same batch may have archived the current conversation.
	if err := activeTopic(ctx, tx, questionTopic); err != nil {
		return false, err
	}
	if questionTopic != j.topic {
		source := messageID
		messageID = newID()
		if _, err := appendMessage(ctx, tx, questionTopic, messageID, question.Detail, nil, nil); err != nil {
			return false, err
		}
		if j.main {
			if err := linkMessage(ctx, tx, source, questionTopic, messageID); err != nil {
				return false, err
			}
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO chat_requests(topic_id,message_id,task_id,proposal,target_rev)
        VALUES($1,$2,NULLIF($3,'')::uuid,$4,0)`, questionTopic, messageID, j.task, question)
	if err == nil && question.Tool == "ask_feedback" && j.task == "" && questionTopic == j.topic && len(j.accepted) == 0 {
		// Only an unambiguous reply to this worker's own question may be
		// forwarded. Merged turns and redirected questions belong to the speaker.
		_, err = tx.Exec(ctx, `UPDATE agent_callbacks c SET question_id=$2 FROM agent_jobs w
         WHERE c.message_id=$1 AND c.action='ask_owner' AND c.job_id=w.id AND c.revision=w.revision
           AND w.state='waiting' AND w.topic_id=$3 AND w.expires_at>now()`, j.id, messageID, topic)
	}
	if err == nil && (!j.interactive || j.task != "" || j.callback != "") {
		open, e := attentionAllowed(ctx, tx, questionTopic, "", policy.now().In(policy.zone), false)
		if e != nil {
			return false, e
		}
		if !open {
			_, err = tx.Exec(ctx, "INSERT INTO attention_waiting(message_id,topic_id) VALUES($1,$2)", messageID, questionTopic)
			return true, err
		}
	}
	if err == nil && !quiet {
		err = queueAlert(ctx, tx, messageID, "update")
	}
	return true, err
}
