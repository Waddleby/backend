package chat

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// A finished dependency can release manual work. A cancelled one cannot.
// Never infer that the owner approved a request or completed a commitment
// from elapsed time. Only link to the still-live owner action.
func followUpItems(ctx context.Context, tx pgx.Tx, topic, area string, now time.Time) ([]briefItem, error) {
	rows, err := tx.Query(ctx, `WITH candidates AS (
 SELECT k.id,k.topic_id,'task' AS kind,k.updated_at AS stamp,k.title,
 CASE WHEN k.state='failed' THEN 'Check failed work'
 WHEN p.deadline<=$1 THEN 'Overdue'
 WHEN p.signal->>'unavailable'='true' THEN 'Check the missing event source'
 WHEN EXISTS(SELECT FROM plan_items i WHERE i.id=ANY(p.requires) AND i.state='cancelled') THEN 'Replace a cancelled prerequisite'
 WHEN t.blocker<>'' THEN 'Blocked · '||t.blocker
 WHEN p.ready AND p.mode='manual' AND (cardinality(p.requires)>0 OR p.signal IS NOT NULL) THEN 'Ready after a dependency cleared'
 WHEN coalesce(p.ready,true) AND coalesce(p.mode,'manual')='manual' AND k.updated_at<=$1::timestamptz-interval '7 days' THEN 'No task update for a week'
 END AS reason
 FROM chat_tasks k JOIN topics t ON t.id=k.topic_id LEFT JOIN plan_readiness p ON p.task_id=k.id
 WHERE k.state IN ('open','failed') AND k.codex_visible
 AND NOT EXISTS(SELECT FROM day_order o WHERE o.task_id=k.id AND o.task_rev=k.rev AND o.day=$3::text::date AND o.preference='later')
 UNION ALL SELECT r.id,r.topic_id,'decision',r.created_at,`+decisionLabel+`,'Still waiting'
 FROM chat_requests r WHERE r.state='pending' AND NOT EXISTS(SELECT FROM attention_waiting h WHERE h.message_id=r.message_id) AND r.created_at<=$1::timestamptz-interval '2 days'
 AND NOT EXISTS(SELECT FROM approval_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM booking_status WHERE request_id=r.id AND reason<>'')
 AND NOT EXISTS(SELECT FROM brief_items WHERE source_id=r.id)
 UNION ALL SELECT c.id,c.topic_id,'obligation',c.due_at,c.title,'Check whether this was completed'
 FROM chat_commitments c WHERE c.state='due' AND c.notice_id IS NOT NULL
 )
 SELECT c.id::text,c.topic_id::text,c.kind,CASE WHEN t.is_chat THEN '' ELSE t.name||' · ' END||c.reason||' · '||c.title
 FROM candidates c JOIN topics t ON t.id=c.topic_id
 WHERE c.reason IS NOT NULL AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND ($2='' OR t.id::text=$2) AND ($4='' OR t.context_state='confirmed' AND t.context_area=$4) AND attention_allowed(topic_area(t.id),$5::text::timestamp,false) AND NOT EXISTS(SELECT FROM snoozed_attention s WHERE s.target=c.id AND s.resume_at>$1)
 ORDER BY c.stamp,c.id LIMIT 5`, now, topic, now.Format(time.DateOnly), area, wall(now))
	if err != nil {
		return nil, err
	}
	return collectBriefItems(rows)
}

func collectBriefItems(rows pgx.Rows) ([]briefItem, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (briefItem, error) {
		var v briefItem
		err := row.Scan(&v.id, &v.topic, &v.kind, &v.body)
		return v, err
	})
}
