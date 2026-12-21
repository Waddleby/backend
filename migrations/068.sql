SET LOCAL search_path=assistant,public;

-- A usefulness rating is independent of an instruction about delivery.
ALTER TABLE delivery_feedback ADD COLUMN revision bigint NOT NULL DEFAULT 1;
ALTER TABLE chat_schedule_runs
    ADD COLUMN rating text NOT NULL DEFAULT '' CHECK (rating IN ('','helpful','dismissed')),
    ADD COLUMN rating_rev bigint NOT NULL DEFAULT 0;
GRANT UPDATE(rating,rating_rev) ON chat_schedule_runs TO assistant_chat;

-- Attribute only feedback on delivered research and decisions that the
-- owner actually selected. Opening a notification is not an endorsement.
CREATE VIEW research_response AS
SELECT r.id,s.topic_id,r.message_id,r.rating,r.rating_rev,r.detail,m.created_at,
    EXISTS (SELECT FROM shortlists l JOIN shortlist_options o ON o.list_id=l.id
            WHERE l.message_id=r.message_id AND l.topic_id=s.topic_id AND o.state='selected') AS chosen
FROM chat_schedule_runs r JOIN chat_schedules s ON s.id=r.schedule_id
JOIN messages m ON m.id=r.message_id JOIN topics t ON t.id=s.topic_id
WHERE s.kind='research' AND r.outcome='delivered' AND m.erased_at IS NULL
  AND m.created_at>=now()-interval '30 days' AND t.codex_visible AND t.in_workspace AND t.state='active';

CREATE VIEW research_signals AS
SELECT topic_id,count(*) FILTER(WHERE rating='helpful') AS useful,
       count(*) FILTER(WHERE rating='dismissed') AS dismissed,count(*) FILTER(WHERE chosen) AS chosen,
       count(*) FILTER(WHERE rating='dismissed')>=2 AND NOT bool_or(chosen OR rating='helpful') AS prefer_brief
FROM research_response WHERE rating<>'' OR chosen GROUP BY topic_id;
GRANT SELECT ON research_response,research_signals TO assistant_chat;

-- Learn again from scratch after positive feedback. An explicit rule wins.
CREATE OR REPLACE VIEW learned_brief AS
 SELECT f.connector,f.account,f.subject,(array_agg(f.event_id ORDER BY f.rated_at DESC, f.event_id))[1] AS event_id
 FROM delivery_feedback f JOIN connector_events e ON e.id=f.event_id
 WHERE f.rating='dismissed' AND f.rated_at>=now()-interval '30 days'
 AND NOT e.priority AND e.watch_id IS NULL AND NOT e.critical
 AND NOT EXISTS(SELECT FROM delivery_feedback yes WHERE (yes.connector,yes.account,yes.subject)=(f.connector,f.account,f.subject)
     AND yes.rating='helpful' AND yes.rated_at>=f.rated_at)
 AND NOT EXISTS(SELECT FROM missed_updates mi WHERE (mi.connector,mi.account,mi.subject)=(f.connector,f.account,f.subject)
     AND mi.recorded_at>=f.rated_at)
 AND NOT EXISTS(SELECT FROM notification_preferences p
    WHERE p.connector=f.connector AND p.account=f.account AND p.subject=f.subject)
 AND NOT EXISTS(SELECT FROM delivery_rules r WHERE r.connector=f.connector AND r.account=f.account
    AND (r.scope='all' OR r.scope='updates' AND f.subject LIKE 'update.%' OR r.scope='repairs' AND f.subject LIKE 'repair.%'))
 GROUP BY f.connector,f.account,f.subject HAVING count(*)>=2;
