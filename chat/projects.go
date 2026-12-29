package chat

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"waddleby.local/waddleby/agenttools"
)

// Changes are named facts from owner turns. Show only the latest correction
// for a label. The original messages stay in the topic's history.
type decisionVersion struct {
	Detail  string    `json:"detail"`
	Reason  string    `json:"reason,omitempty"`
	Date    time.Time `json:"date"`
	Effects []string  `json:"effects,omitempty"`
}

type projectDecision struct {
	Reason   string            `json:"reason,omitempty"`
	Effects  []string          `json:"effects,omitempty"`
	Earlier  []decisionVersion `json:"earlier,omitempty"`
	ID       string            `json:"id"`
	Topic    string            `json:"topicId"`
	Message  string            `json:"messageId"`
	Label    string            `json:"label"`
	Detail   string            `json:"detail"`
	Date     time.Time         `json:"date"`
	Affected int               `json:"affected"`
}

const decisionFields = `jsonb_build_object('id',id,'topicId',topic_id,'messageId',message_id,
 'label',label,'detail',detail,'date',date_trunc('second',created_at),'affected',cardinality(affected))`
const latestDecisions = `SELECT DISTINCT ON(c.topic_id,lower(c.label)) c.*
 FROM project_changes c JOIN messages m ON m.id=c.message_id AND m.erased_at IS NULL `
const decisionOrder = ` ORDER BY c.topic_id,lower(c.label),c.created_at DESC,c.id`
const visibleDecisions = `(SELECT jsonb_agg(` + decisionFields + ` || jsonb_build_object(
 'reason',reason,'effects',effects,'earlier',(SELECT jsonb_agg(jsonb_build_object(
    'date',date_trunc('second',past.created_at),'detail',past.detail,'reason',past.reason,'effects',past.effects)
    ORDER BY past.created_at DESC,past.id) FROM
   (SELECT c.* FROM project_changes c JOIN messages m ON m.id=c.message_id AND m.erased_at IS NULL
    WHERE c.topic_id=ranked.topic_id AND lower(c.label)=lower(ranked.label) AND c.id<>ranked.id
    ORDER BY c.created_at DESC,c.id LIMIT 6) past)) ORDER BY created_at DESC,id) FROM
 (SELECT *,row_number() OVER(PARTITION BY topic_id ORDER BY created_at DESC,id) AS pos
  FROM (` + latestDecisions + decisionOrder + `) current) ranked WHERE pos<=20)`

type projectWork struct {
	ID      string `json:"id"`
	Topic   string `json:"topicId"`
	Kind    string `json:"kind"`
	Title   string `json:"title,omitempty"`
	Detail  string `json:"detail,omitempty"`
	State   string `json:"state"`
	version string
}

const adjustableWork = `(SELECT * FROM project_work UNION ALL
 SELECT m.schedule_id,m.topic_id,'monitor',m.title,m.detail,m.status,m.rev::text,m.started_at FROM current_monitors m
 WHERE m.status='active') work`

// The speaker needs labels and brief metadata, never the other topic's
// private history, document text or research result.
func projectContext(ctx context.Context, tx pgx.Tx, current string, topics []WorkTopic) ([]projectWork, []projectDecision, error) {
	ids := make([]string, len(topics))
	for i, t := range topics {
		ids[i] = t.ID
	}
	var facts []projectDecision
	if err := tx.QueryRow(ctx, `SELECT jsonb_agg(`+decisionFields+` || CASE WHEN topic_id=$2 THEN jsonb_build_object('reason',reason,'effects',effects) ELSE '{}'::jsonb END ORDER BY created_at DESC,id) FROM
 (SELECT * FROM (`+latestDecisions+` WHERE c.topic_id=ANY($1::uuid[]) AND agent_sees(c.message_id)`+decisionOrder+`) current
 ORDER BY created_at DESC,id LIMIT 10) latest`, ids, current).Scan(&facts); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text,topic_id::text,kind,CASE WHEN kind='research' THEN '' ELSE title END,detail,state,version
 FROM `+adjustableWork+` WHERE topic_id=ANY($1::uuid[]) ORDER BY updated_at DESC,id LIMIT 16`, ids)
	if err != nil {
		return nil, nil, err
	}
	work, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectWork, error) {
		var w projectWork
		err := row.Scan(&w.ID, &w.Topic, &w.Kind, &w.Title, &w.Detail, &w.State, &w.version)
		return w, err
	})
	return work, facts, err
}

func (j *Job) replan(ctx context.Context, tx pgx.Tx, mid string, p agenttools.Proposal, topicRevs map[string]int64, policy SchedulePolicy) error {
	if p.Reference != "" && (j.main || !agenttools.Quotes(j.owner, p.Reference)) {
		return ErrWorkInvalid
	}
	rev := topicRevs[p.Target]
	if !j.interactive || j.task != "" || j.scheduled || j.callback != "" || j.event || j.owner == "" || currentOnly(j.owner) || rev < 1 || !j.main && p.Target != j.topic {
		return ErrWorkInvalid
	}
	if err := activeRevision(ctx, tx, p.Target, rev); err != nil {
		return err
	}
	if j.main {
		if err := linkTopic(ctx, tx, mid, p.Target); err != nil {
			return err
		}
	}
	var same bool
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT lower(detail)=lower($3) FROM project_changes c
   JOIN messages m ON m.id=c.message_id AND m.erased_at IS NULL
   WHERE c.topic_id=$1 AND lower(c.label)=lower($2) ORDER BY c.created_at DESC,c.id LIMIT 1),false)`, p.Target, p.Title, p.Detail).Scan(&same)
	if err != nil || same {
		return err
	}

	// Compare all requested identities and versions before touching any
	// schedule. A result may have arrived while the speaker was thinking.
	briefs := map[string]string{}
	var tasks, affected, effects []string
	var search, replaced string
	for _, change := range p.Adjustments {
		i := slices.IndexFunc(j.projectWork, func(w projectWork) bool { return w.ID == change.ID && w.Topic == p.Target })
		if i < 0 {
			return ErrWorkInvalid
		}
		w := j.projectWork[i]
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM `+adjustableWork+` WHERE id=$1 AND topic_id=$2 AND kind=$3 AND version=$4)`, w.ID, w.Topic, w.Kind, w.version).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errNewInput
		}
		if change.Brief != "" {
			if j.noResearch || !policy.scheduledAI {
				return ErrWorkChanged
			}
			if err := tx.QueryRow(ctx, "SELECT NOT paused AND initiative<>'Quiet' FROM chat_automation").Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return ErrWorkChanged
			}
		}
		switch w.Kind {
		case "monitor":
			revision, err := strconv.ParseInt(w.version, 10, 64)
			if err != nil {
				return err
			}
			if err := controlMonitor(ctx, tx, w.ID, revision, "replan", change.Brief); err != nil {
				return err
			}
		case "task":
			tasks = append(tasks, w.ID)
			briefs[w.ID] = change.Brief
		case "research":
			if change.Brief != "" && search != "" {
				return ErrWorkInvalid
			}
			if change.Brief != "" {
				search, replaced = change.Brief, change.ID
			}
			if err := retireResearch(ctx, tx, w.ID); err != nil {
				return err
			}
		default:
			return ErrWorkInvalid
		}
		affected = append(affected, w.ID)
		name := w.Title
		if name == "" {
			name = w.Detail
		}
		effects = append(effects, w.Kind+" · "+name)
	}
	if err := reviseSteps(ctx, tx, tasks, briefs); err != nil {
		return err
	}
	if search != "" {
		id, err := j.applySchedule(ctx, tx, agenttools.Proposal{Tool: "research_topic", Detail: search}, p.Target, topicRevs)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO research_editions(schedule_id,document_id,revision)
 SELECT $1,d.id,d.rev FROM research_editions h JOIN chat_documents d ON d.id=h.document_id
 WHERE h.schedule_id=$2 AND d.following AND d.rev=h.revision`, id, replaced); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO chat_schedule_links(message_id,schedule_id,position) VALUES($1,$2,0) ON CONFLICT DO NOTHING", mid, id); err != nil {
			return err
		}
	}
	topicMessage := mid
	if j.main {
		topicMessage = newID()
		body := p.Title + " · " + p.Detail
		if p.Next != "" && p.Next != "-" {
			body += "\n" + p.Next
		}
		if _, err = appendMessage(ctx, tx, p.Target, topicMessage, body, nil, nil); err != nil {
			return err
		}
		if err = inherit(ctx, tx, topicMessage, mid); err != nil {
			return err
		}
		if err = linkMessage(ctx, tx, mid, p.Target, topicMessage); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO chat_topic_notes(note_id,source_id,topic_id) VALUES($1,$2,$3)", topicMessage, mid, p.Target); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO project_changes(topic_id,message_id,label,detail,affected,reason,effects)
 VALUES($1,$2,$3,$4,coalesce($5::uuid[],'{}'),nullif($6,''),coalesce($7::text[],'{}'))`, p.Target, topicMessage, p.Title, p.Detail, affected, p.Reference, effects)
	if err != nil {
		return err
	}
	if err := markDocuments(ctx, tx, p.Target, topicMessage, "decision"); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE topics SET work_rev=work_rev+1,rev=rev+1,
 status_line=coalesce(nullif($2,''),status_line), next_step=CASE $3 WHEN '-' THEN '' WHEN '' THEN next_step ELSE $3 END,
 blocker=CASE $4 WHEN '-' THEN '' WHEN '' THEN blocker ELSE $4 END WHERE id=$1`, p.Target, p.Status, p.Next, p.Blocker)
	if err == nil {
		// A repeated fact returns above without advancing the revision. Later
		// actions in this reply must still address the original revision.
		topicRevs[p.Target]++
	}
	return err
}

// A corrected assumption invalidates its entire chain. Re-enable only the
// replacements the speaker explicitly supplied for this project. Cross-topic
// dependents receive a review flag, never the text of the decision.
func reviseSteps(ctx context.Context, tx pgx.Tx, tasks []string, briefs map[string]string) error {
	if len(tasks) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE impacted(id) AS (
    SELECT unnest($1::uuid[]) UNION
    SELECT p.task_id FROM impacted i JOIN task_plans p ON i.id=ANY(p.requires)
      JOIN project_work w ON w.id=p.task_id AND w.kind='task'
 ) SELECT id::text FROM impacted`, tasks)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := stopStep(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE chat_documents d SET outdated=true FROM chat_tasks t
      WHERE t.id=$1 AND t.result_id=d.message_id AND t.topic_id=d.topic_id`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE task_plans SET review=($2=''),detail=coalesce(nullif($2,''),detail),schedule_id=NULL,basis='' WHERE task_id=$1`, id, briefs[id]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE chat_tasks SET state='open',rev=rev+1,result_id=NULL,status='',updated_at=now() WHERE id=$1`, id); err != nil {
			return err
		}
	}
	return nil
}

func retireResearch(ctx context.Context, tx pgx.Tx, id string) error {
	var rev int64
	var active bool
	err := tx.QueryRow(ctx, `SELECT rev,due_at IS NOT NULL OR EXISTS(SELECT FROM chat_schedule_runs WHERE schedule_id=$1 AND outcome='running')
 FROM chat_schedules WHERE id=$1 AND kind='research' AND NOT superseded AND NOT cancelled`, id).Scan(&rev, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWorkChanged
	}
	if err != nil {
		return err
	}
	if active {
		if err = changeSchedule(ctx, tx, "cancel_schedule", id, rev, "", ""); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `WITH marked AS (UPDATE chat_documents SET outdated=true
 WHERE message_id IN(SELECT message_id FROM chat_schedule_runs WHERE schedule_id=$1)),
 held AS (UPDATE chat_schedule_runs SET outcome='cancelled' WHERE schedule_id=$1 AND outcome='deferred' RETURNING id),
 removed AS (DELETE FROM brief_items WHERE source_id IN(SELECT id FROM held))
 UPDATE chat_schedules SET superseded=true WHERE id=$1`, id)
	return err
}
