SET LOCAL search_path=assistant,public;

-- A snooze changes attention, never the work, its deadlines or its authority.
CREATE TABLE attention_snoozes (
    kind text NOT NULL CHECK(kind IN ('decision','commitment','task','skill','records')),
    target uuid NOT NULL,
    basis text NOT NULL,
    resume_at timestamptz NOT NULL,
    PRIMARY KEY(kind,target)
);
CREATE INDEX attention_due ON attention_snoozes(resume_at);
GRANT SELECT,INSERT,UPDATE,DELETE ON attention_snoozes TO assistant_chat;

-- Each basis identifies the version that was visible to the owner. A new
-- record must break a group snooze. Changed and resolved work drops out.
CREATE VIEW pending_attention AS
SELECT 'decision' AS kind,r.id AS target,r.state||'/'||coalesce(w.state,'') AS basis,r.message_id,
       w.state='pending' AS approval
FROM chat_requests r LEFT JOIN connector_writes w ON w.request_id=r.id
WHERE r.state='pending' OR (w.state='unknown' AND w.checked_at IS NULL)
UNION ALL
SELECT 'commitment',id,revision::text,notice_id,false FROM chat_commitments
 WHERE state IN ('waiting','due')
UNION ALL
SELECT 'task',id,rev::text||'/'||state,NULL,false FROM chat_tasks
 WHERE codex_visible AND state IN ('open','failed','waiting')
UNION ALL
SELECT 'skill',id,rev::text,NULL,false FROM personal_skills WHERE state='proposed'
UNION ALL
SELECT 'records',t.id,md5(string_agg(r.id::text,',' ORDER BY r.id)),NULL,false
 FROM project_records r JOIN messages m ON m.id=r.source_id CROSS JOIN topics t
 WHERE t.is_chat AND m.erased_at IS NULL AND r.status='review' AND NOT r.effects ? 'duplicate'
 GROUP BY t.id;

CREATE VIEW snoozed_attention AS
 SELECT s.kind,s.target,s.resume_at,p.message_id,p.approval
 FROM attention_snoozes s JOIN pending_attention p USING(kind,target,basis);
GRANT SELECT ON pending_attention,snoozed_attention TO assistant_chat;
