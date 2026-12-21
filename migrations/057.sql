SET LOCAL search_path=assistant,public;

-- For You is derived from published evidence. Suppression is the only new
-- state. A later, different quote can matter, a duplicate check cannot.
CREATE TABLE opportunity_dismissals (
 source_id uuid PRIMARY KEY,
 fingerprint text NOT NULL,
 dismissed_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE ON opportunity_dismissals TO assistant_chat;

-- A held or withdrawn check must not become an opportunity. For a task
-- driven by an event, the current receipt must still back the published work.
CREATE VIEW opportunity_sources AS
 SELECT r.id,r.message_id,r.schedule_id FROM chat_schedule_runs r
 JOIN chat_schedules s ON s.id=r.schedule_id
 JOIN topics t ON t.id=s.topic_id
 JOIN messages m ON m.id=r.message_id AND m.erased_at IS NULL
 LEFT JOIN task_plans p ON p.schedule_id=s.id
 LEFT JOIN plan_signals g ON g.task_id=p.task_id
 WHERE r.outcome='delivered' AND r.limits_rev=t.limits_rev AND t.in_workspace AND t.codex_visible AND t.state='active'
 AND NOT s.cancelled AND NOT s.superseded AND s.kind IN ('research','monitor')
 AND r.started_at>now()-interval '7 days'
 AND (g.task_id IS NULL OR g.receipt IS NOT NULL AND right(p.basis,1+length(g.receipt))=':'||g.receipt);
GRANT SELECT ON opportunity_sources TO assistant_chat;
