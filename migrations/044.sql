SET LOCAL search_path = assistant, public;

ALTER TABLE notification_preferences DROP CONSTRAINT notification_preferences_choice_check,
 ADD CHECK(choice IN ('helpful','quiet','less','mute','repeat')),
 ADD COLUMN revision bigint NOT NULL DEFAULT 1;
-- One editable signal per observation. Do not copy message contents.
CREATE TABLE delivery_feedback (
 event_id uuid PRIMARY KEY REFERENCES connector_events ON DELETE CASCADE,
 connector text NOT NULL, account text NOT NULL, subject text NOT NULL,
 rating text NOT NULL CHECK(rating IN ('helpful','quiet','less','mute','repeat','dismissed')),
 rated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX feedback_recent ON delivery_feedback(connector,account,subject,rated_at DESC);
INSERT INTO delivery_feedback
 SELECT e.id,e.connector,e.account,p.subject,'dismissed',e.received_at
 FROM connector_events e JOIN wake_preferences p USING(id)
 WHERE e.reason='dismissed' AND e.received_at>=now()-interval '30 days' AND p.subject<>'';
INSERT INTO delivery_feedback
 SELECT p.event_id,p.connector,p.account,p.subject,p.choice,e.received_at
 FROM notification_preferences p JOIN connector_events e ON e.id=p.event_id
 ON CONFLICT(event_id) DO UPDATE SET rating=excluded.rating;
GRANT SELECT,INSERT,UPDATE,DELETE ON delivery_feedback TO assistant_chat;

CREATE VIEW learned_brief AS
 SELECT f.connector,f.account,f.subject,(array_agg(f.event_id ORDER BY f.rated_at DESC, f.event_id))[1] AS event_id
 FROM delivery_feedback f
 JOIN connector_events e ON e.id=f.event_id
 WHERE f.rating='dismissed' AND f.rated_at>=now()-interval '30 days'
 AND NOT e.priority AND e.watch_id IS NULL AND NOT e.critical
 AND NOT EXISTS(SELECT FROM notification_preferences p
    WHERE p.connector=f.connector AND p.account=f.account AND p.subject=f.subject)
 AND NOT EXISTS(SELECT FROM delivery_rules r WHERE r.connector=f.connector AND r.account=f.account
    AND (r.scope='all' OR r.scope='updates' AND f.subject LIKE 'update.%' OR r.scope='repairs' AND f.subject LIKE 'repair.%'))
 GROUP BY f.connector,f.account,f.subject HAVING count(*)>=2;
GRANT SELECT ON learned_brief TO assistant_chat;
