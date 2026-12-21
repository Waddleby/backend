SET LOCAL search_path=assistant,public;

-- This revision changes only on a material change of project requirements.
-- A new chat message or a sidebar pin must not invalidate a research result.
ALTER TABLE topics ADD COLUMN project_limits jsonb NOT NULL DEFAULT '{}',
 ADD COLUMN limits_rev bigint NOT NULL DEFAULT 0;
GRANT UPDATE(project_limits,limits_rev) ON topics TO assistant_chat;
ALTER TABLE chat_schedule_runs ADD COLUMN limits_rev bigint NOT NULL DEFAULT 0;
GRANT INSERT(limits_rev) ON chat_schedule_runs TO assistant_chat;
ALTER TABLE shortlists ADD COLUMN limits_rev bigint NOT NULL DEFAULT 0;
GRANT UPDATE(limits_rev) ON shortlists TO assistant_chat;

-- Preserve the previous observation as history without reusing a match
-- produced under a different set of dates or requirements.
ALTER VIEW plan_signals RENAME TO observed_plan_signals;
CREATE VIEW plan_signals AS
 SELECT g.task_id,g.kind,g.reference,g.title,g.baseline,g.unavailable,
 CASE WHEN g.kind<>'monitor' OR EXISTS(
    SELECT FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id JOIN topics t ON t.id=s.topic_id
    WHERE r.id=CASE WHEN g.kind='monitor' THEN g.receipt::uuid END AND r.limits_rev=t.limits_rev) THEN g.receipt END AS receipt
 FROM observed_plan_signals g;
CREATE OR REPLACE VIEW plan_readiness AS
 SELECT p.task_id,p.mode,p.detail,p.requires,p.deadline,p.schedule_id,p.basis,p.topic_id,p.state,p.rev,p.updated_at,
 p.ready AND (g.task_id IS NULL OR g.receipt IS NOT NULL) ready,
 p.current_basis||coalesce(':'||g.receipt,'') AS current_basis,p.dependencies,
 CASE WHEN g.task_id IS NOT NULL THEN jsonb_build_object('kind',g.kind,'id',g.reference,'title',g.title,
 'matched',g.receipt IS NOT NULL,'unavailable',g.unavailable) END AS signal
 FROM plan_requirements p LEFT JOIN plan_signals g ON g.task_id=p.task_id;
GRANT SELECT ON plan_signals TO assistant_chat;

