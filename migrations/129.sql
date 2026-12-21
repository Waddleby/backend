SET LOCAL search_path=assistant,public;
ALTER TABLE workflows ADD COLUMN held boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX one_workflow_draft ON workflows(topic) WHERE state='draft';


ALTER TABLE chat_documents ADD COLUMN pinned_app boolean NOT NULL DEFAULT false,
 ADD COLUMN app_alerts boolean NOT NULL DEFAULT false;
GRANT UPDATE(pinned_app,app_alerts) ON chat_documents TO assistant_chat;


-- Optional, account-local routing hints. No device readings enter chat.
ALTER TABLE push_devices ADD COLUMN adaptive boolean NOT NULL DEFAULT false,
 ADD COLUMN preferred_until timestamptz, ADD COLUMN defer_until timestamptz;


-- Reuse the review records, never capture connector payloads or a second copy
-- of owner messages. Unattributed historical dismissals remain unassigned.
ALTER TABLE opportunity_dismissals ADD COLUMN topic_id uuid REFERENCES topics ON DELETE CASCADE, ADD COLUMN feedback_seq bigint;
ALTER TABLE routine_ideas ADD COLUMN reviewed_at timestamptz;
GRANT UPDATE(reviewed_at) ON routine_ideas TO assistant_chat;
ALTER TABLE workflow_turns ADD COLUMN reviewed_at timestamptz;

CREATE VIEW learning_outcomes AS
 WITH eligible AS (
 SELECT t.id,coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON b.chat_id=x.id
 WHERE x.is_chat OR x.id=t.id),0) AS floor
 FROM topics t WHERE t.state IN ('active','archived') AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 ), outcomes(topic_id,at,kind,seq) AS (
 SELECT d.topic_id,d.created_at,'Answers corrected',d.seq
 FROM chat_quotes q JOIN dream_material d ON d.source=q.message_id AND d.speaker='owner'
 WHERE q.correction_for IS NOT NULL
 UNION ALL
 SELECT w.topic,r.reviewed_at,CASE r.outcome WHEN 'completed' THEN 'Workflow steps confirmed'
 WHEN 'denied' THEN 'Workflow steps declined' ELSE 'Workflow steps unconfirmed' END,e.seq
 FROM workflow_turns r JOIN workflows w ON w.id=r.workflow JOIN chat_entries e ON e.message_id=r.origin
 JOIN messages m ON m.id=r.origin AND m.erased_at IS NULL
 WHERE r.outcome IS NOT NULL AND r.reviewed_at IS NOT NULL
 UNION ALL
 SELECT s.topic_id,f.rated_at,CASE WHEN f.helpful THEN 'Skills marked useful' ELSE 'Skills marked missed' END,e.seq
 FROM skill_feedback f JOIN personal_skills s ON s.id=f.skill_id JOIN chat_entries e ON e.message_id=s.origin
 JOIN messages m ON m.id=s.origin AND m.erased_at IS NULL
 UNION ALL
 SELECT i.topic_id,i.reviewed_at,CASE i.state WHEN 'enabled' THEN 'Routines accepted' ELSE 'Routines dismissed' END,
 (SELECT min(seq) FROM dream_material d WHERE d.source=ANY(i.sources) HAVING count(*)=cardinality(i.sources))
 FROM routine_ideas i WHERE i.reviewed_at IS NOT NULL
 UNION ALL
 SELECT d.topic_id,d.dismissed_at,'Suggestions dismissed',d.feedback_seq FROM opportunity_dismissals d WHERE d.topic_id IS NOT NULL
 UNION ALL
 SELECT e.topic_id,f.rated_at,CASE f.rating WHEN 'helpful' THEN 'Updates marked useful'
 WHEN 'dismissed' THEN 'Updates dismissed' ELSE 'Updates with changed delivery' END,m.seq
 FROM delivery_feedback f JOIN connector_events e ON e.id=f.event_id
 JOIN connector_accounts a ON a.id=f.connector AND a.account=f.account
 JOIN chat_entries m ON m.message_id=e.message_id
 JOIN messages msg ON msg.id=m.message_id AND msg.erased_at IS NULL
 )
 SELECT o.topic_id,o.at,o.kind FROM outcomes o JOIN eligible t ON t.id=o.topic_id
 WHERE o.seq>t.floor;
GRANT SELECT ON learning_outcomes TO assistant_chat;


ALTER TABLE program_runs ADD COLUMN failures int NOT NULL DEFAULT 0,
 ADD COLUMN alert_sent boolean NOT NULL DEFAULT false;
GRANT UPDATE(failures,alert_sent) ON program_runs TO assistant_chat;
GRANT DELETE ON workflow_turns TO assistant_chat;

