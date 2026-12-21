SET LOCAL search_path=assistant,public;

-- An event is an extra prerequisite, never a grant to a connector. The
-- reference is retained when a watch is deleted so a plan fails closed.
CREATE TABLE task_signals (
 task_id uuid PRIMARY KEY REFERENCES task_plans ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN ('monitor','homeassistant','github','linear','notion')),
 reference text NOT NULL,
 title text NOT NULL,
 binding text NOT NULL,
 baseline text NOT NULL,
 armed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
GRANT SELECT,INSERT,DELETE ON task_signals TO assistant_chat;

-- Only the authenticated owner sees these choices. Revision stamps distinguish
-- accounts and definitions without exposing an account ID, body or token.
CREATE VIEW plan_sources AS
 SELECT 'monitor' AS kind,m.schedule_id::text AS reference,m.title,m.topic_id,
 m.definition::text AS binding,m.rev::text AS version,m.status='active' AS selectable
 FROM current_monitors m WHERE m.status IN ('active','met') AND m.ends_at>now()
 AND (m.task_id IS NULL OR EXISTS(SELECT FROM chat_tasks t WHERE t.id=m.task_id AND t.topic_id=m.topic_id AND t.state NOT IN ('cancelled','done')))
 UNION ALL
 SELECT 'homeassistant',w.id::text,w.title,w.topic_id,w.rev::text,w.rev::text,true
 FROM home_watches w JOIN connector_accounts a ON a.id='homeassistant' AND a.account=w.account
 WHERE NOT w.paused AND (w.expires IS NULL OR w.expires>now()) AND a.seen_at>now()-interval '60 seconds'
 UNION ALL
 SELECT a.id,r->>'id',r->>'id',NULL,encode(sha256(convert_to(a.account,'UTF8')),'hex'),
 encode(sha256(convert_to(a.account||chr(31)||(r->>'version'),'UTF8')),'hex'),true
 FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.id IN ('github','linear','notion') AND a.seen_at>now()-interval '60 seconds'
 AND r->>'version'<>'' AND r->>'id'<>'' AND coalesce(r->>'excluded','false')<>'true'
 AND NOT EXISTS(SELECT FROM notification_preferences f WHERE f.connector=a.id AND f.account=a.account AND f.subject=r->>'id' AND f.choice='mute');
GRANT SELECT ON plan_sources TO assistant_chat;

-- Resolve just the newest valid receipt on every admission, completion and
-- delayed delivery. A previous match cannot stand in for a later reversal.
CREATE VIEW plan_signals AS
 SELECT g.task_id,g.kind,g.reference,g.title,g.baseline,src.binding IS NULL AS unavailable,
 CASE WHEN src.binding IS NULL THEN NULL
 WHEN g.kind='monitor' THEN (
  SELECT r.run_id::text FROM topic_monitors m JOIN monitor_readings r ON r.schedule_id=m.schedule_id
    AND r.definition=m.definition AND r.observed_at=m.last_checked
  WHERE m.schedule_id=g.reference::uuid AND r.observed_at>g.armed_at AND m.matched AND r.matched
    AND r.value=m.last_value ORDER BY r.run_id LIMIT 1)
 WHEN g.kind='homeassistant' THEN (
  SELECT extract(epoch FROM w.last_fire)::text FROM home_watches w WHERE w.id=g.reference::uuid
    AND w.last_fire>g.armed_at AND w.checked>now()-interval '60 seconds' AND w.fired
    AND (CASE WHEN w.routine='{}' THEN w.since IS NOT NULL ELSE w.current_event IS NOT NULL END))
 WHEN src.version<>g.baseline THEN (
  SELECT e.id::text FROM connector_events e JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
  WHERE e.connector=g.kind AND e.resource_id=g.reference AND e.resource_id<>'' AND e.resource_version<>''
    AND e.received_at>g.armed_at AND e.observed_at>g.armed_at
    AND a.resources @> jsonb_build_array(jsonb_build_object('id',g.reference,'version',e.resource_version))
  ORDER BY e.observed_at DESC,e.id LIMIT 1)
 END AS receipt
 FROM task_signals g LEFT JOIN plan_sources src ON src.kind=g.kind AND src.reference=g.reference AND src.binding=g.binding;
ALTER VIEW plan_readiness RENAME TO plan_requirements;
CREATE VIEW plan_readiness AS
 SELECT p.task_id,p.mode,p.detail,p.requires,p.deadline,p.schedule_id,p.basis,p.topic_id,p.state,p.rev,p.updated_at,
 p.ready AND (g.task_id IS NULL OR g.receipt IS NOT NULL) ready,
 p.current_basis||coalesce(':'||g.receipt,'') AS current_basis,p.dependencies,
 CASE WHEN g.task_id IS NOT NULL THEN jsonb_build_object('kind',g.kind,'id',g.reference,'title',g.title,
 'matched',g.receipt IS NOT NULL,'unavailable',g.unavailable) END AS signal
 FROM plan_requirements p LEFT JOIN plan_signals g ON g.task_id=p.task_id;
GRANT SELECT ON plan_signals,plan_readiness TO assistant_chat;
