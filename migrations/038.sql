SET LOCAL search_path = assistant, public;

-- Route and investigate are separate leases. Recovery uses the first
-- event ID, the original batch and the exact returned citation handles.
ALTER TABLE inference_attempts DROP CONSTRAINT inference_attempts_kind_check,
 ADD CONSTRAINT inference_attempts_kind_check CHECK(kind IN
 ('chat','task','schedule','research','part','merge','connector','critical','triage','route','investigate'));
ALTER TABLE connector_events ADD COLUMN stage text NOT NULL DEFAULT '' CHECK(stage IN ('','route','investigate'));
ALTER TABLE brief_items ADD COLUMN draft jsonb;
GRANT INSERT(draft),SELECT(draft) ON brief_items TO assistant_chat;

-- Only identities and revisions belong here. Text belongs to the original
-- observation, the notice, or the owner's review card.
CREATE TABLE event_findings (
 event_id uuid PRIMARY KEY REFERENCES connector_events ON DELETE CASCADE,
 identity text NOT NULL CHECK(length(identity)=64),
 revision bigint NOT NULL CHECK(revision>0),
 kind text NOT NULL CHECK(kind IN ('conflict','opportunity','update','resolved','uncertain')),
 members jsonb NOT NULL CHECK(jsonb_typeof(members)='array' AND jsonb_array_length(members) BETWEEN 2 AND 7),
 reference text NOT NULL DEFAULT '',
 generation bigint NOT NULL DEFAULT 0,
 comparator text NOT NULL DEFAULT '',
 thread text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(identity,revision)
);
CREATE INDEX event_finding_time ON event_findings(created_at);
GRANT SELECT,INSERT ON event_findings TO assistant_chat;

-- Both searches and final decisions verify the material that may still be
-- used. A dropped connection is reversible. A replaced or hidden observation
-- permanently invalidates an unspent approval when the next snapshot lands.
CREATE VIEW investigation_resources AS
 SELECT a.id AS source,a.account,r->>'id' AS resource,r->>'version' AS version,
    NOT (coalesce((r->>'excluded')::boolean,false) OR coalesce((r->'booking'->>'excluded')::boolean,false)
      OR EXISTS(SELECT FROM notification_preferences p WHERE p.connector=a.id AND p.account=a.account AND p.choice='mute'
        AND (p.subject=r->>'id' OR a.id='google' AND r->>'id' LIKE 'mail:%' AND p.subject='from:'||split_part(r->>'state',' · ',1)))) AS enabled,
    coalesce(a.seen_at>now()-interval '60 seconds' AND a.read_at>now()-interval '5 minutes'
      AND NOT (a.last_gap='read_failed' AND coalesce(a.gap_at>a.read_at,false)),false) AS fresh,
    r AS observation
 FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.id IN ('google','github','linear','notion','homeassistant') AND coalesce(r->>'version','')<>'';

CREATE VIEW finding_status AS
 SELECT f.event_id,CASE
 WHEN EXISTS(SELECT FROM event_findings n WHERE n.identity=f.identity AND n.revision>f.revision)
   THEN 'superseded'
 WHEN f.generation>0 AND NOT EXISTS(SELECT FROM booking_findings b
   WHERE b.account=e.account AND b.reference=f.reference AND b.generation=f.generation) THEN 'superseded'
 WHEN f.thread<>'' AND EXISTS(SELECT FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
   WHERE a.id='google' AND a.account=e.account AND r->>'thread'=f.thread
   AND NOT f.members @> jsonb_build_array(jsonb_build_object('source','google','resource',r->>'id','version',r->>'version'))) THEN 'superseded'
 WHEN EXISTS(SELECT FROM jsonb_array_elements(f.members) x WHERE x->>'source'='history'
    AND NOT EXISTS(SELECT FROM messages m JOIN chat_entries c ON c.message_id=m.id
        JOIN chat_memory h ON h.chat_id=m.topic_id
        WHERE m.id::text=x->>'resource' AND h.chat_id::text=x->>'account' AND c.seq>h.context_floor
        AND c.seq::text=x->>'version' AND m.author='owner' AND m.erased_at IS NULL AND NOT c.memory_command))
   THEN 'superseded'
 WHEN EXISTS(SELECT FROM jsonb_array_elements(f.members) x WHERE x->>'source'<>'history'
    AND NOT EXISTS(SELECT FROM investigation_resources r WHERE r.source=x->>'source' AND r.account=x->>'account'
      AND r.resource=x->>'resource' AND r.version=x->>'version' AND r.enabled)) THEN 'superseded'
 WHEN EXISTS(SELECT FROM jsonb_array_elements(f.members) x JOIN connector_accounts a ON a.id=x->>'source'
   WHERE a.seen_at<=now()-interval '60 seconds' OR a.read_at IS NULL OR a.read_at<=now()-interval '5 minutes'
    OR (a.last_gap='read_failed' AND a.gap_at>a.read_at)) THEN 'unverified'
 ELSE '' END AS reason
 FROM event_findings f JOIN connector_events e ON e.id=f.event_id;

CREATE OR REPLACE VIEW wake_status AS
SELECT e.id,e.message_id,CASE
 WHEN a.account<>e.account OR t.state<>'active' THEN 'inactive'
 WHEN f.reason<>'' THEN f.reason
 WHEN e.evidence_key IS NOT NULL AND NOT EXISTS(
   SELECT FROM connector_accounts x WHERE x.id=e.evidence_service AND x.account=e.evidence_account
   AND x.seen_at>now()-interval '90 seconds' AND x.resources @> jsonb_build_array(jsonb_build_object('id',e.evidence_key,'version',e.evidence_rev))) THEN 'unverified'
 WHEN e.resource_id='' OR e.historical THEN ''
 WHEN a.seen_at<now()-interval '90 seconds' THEN 'unverified'
 WHEN a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version)) THEN ''
 WHEN NOT (a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id))) THEN 'unverified'
 ELSE 'superseded' END AS reason
FROM connector_events e JOIN connector_accounts a ON a.id=e.connector LEFT JOIN topics t ON t.id=e.topic_id
LEFT JOIN finding_status f ON f.event_id=e.id;

-- An AI draft is bound to the same immutable evidence as its finding.
-- The old deterministic approval contract still requires active mode.
CREATE OR REPLACE VIEW approval_status AS
SELECT w.request_id,w.connector,w.account,CASE
 WHEN w.digest IS NULL OR w.binding IS NULL OR a.account<>w.account OR NOT (r.proposal->>'operation'=ANY(a.operations))
   OR w.binding->>'message'<>r.message_id::text OR t.state<>'active' OR m.erased_at IS NOT NULL
   OR (w.binding->>'expires')::bigint<=extract(epoch FROM now()) THEN 'changed'
 WHEN w.binding ? 'investigation' AND NOT EXISTS(
   SELECT FROM event_findings f JOIN connector_events e ON e.id=f.event_id
   WHERE f.event_id::text=w.binding->>'investigation' AND e.message_id=r.message_id
   AND jsonb_array_length(f.members)=jsonb_array_length(w.binding->'evidence')
   AND f.members @> (w.binding->'evidence')) THEN 'changed'
 WHEN w.binding ? 'reference' AND NOT EXISTS(
   SELECT FROM booking_findings f WHERE f.account=w.account AND f.reference=w.binding->>'reference'
   AND f.generation=(w.binding->>'generation')::bigint AND f.state='conflict' AND (f.mode='active' OR f.mode='shadow' AND EXISTS(
     SELECT FROM event_findings ai WHERE ai.event_id::text=w.binding->>'investigation'
     AND ai.reference=f.reference AND ai.generation=f.generation AND ai.members @> f.members AND f.members @> ai.members
  ))) THEN 'changed'
 WHEN EXISTS(SELECT FROM jsonb_array_elements(w.binding->'evidence') e WHERE NOT EXISTS(
   SELECT FROM connector_accounts x WHERE x.id=e->>'source' AND x.account=e->>'account'
   AND x.resources @> jsonb_build_array(jsonb_build_object('id',e->>'resource','version',e->>'version')))) THEN 'changed'
 WHEN w.resource_version<>'' AND NOT a.resources @> jsonb_build_array(jsonb_build_object(
   'id',r.proposal->>'destination','version',w.resource_version,'writable',true)) THEN 'changed'
 WHEN EXISTS(SELECT FROM wake_status WHERE message_id=r.message_id AND reason IN ('inactive','superseded')) THEN 'changed'
 WHEN a.seen_at<=now()-interval '60 seconds' OR a.read_at IS NULL OR a.read_at<=now()-interval '5 minutes'
   OR a.gap_at>a.read_at AND a.last_gap='read_failed'
   OR EXISTS(SELECT FROM connector_sync s WHERE s.status='partial' AND s.connector<>'google'
      AND (s.connector=w.connector AND s.account=w.account
           OR w.binding->'evidence' @> jsonb_build_array(jsonb_build_object('source',s.connector,'account',s.account))))
   OR EXISTS(SELECT FROM wake_status WHERE message_id=r.message_id AND reason<>'')
   OR EXISTS(SELECT FROM jsonb_array_elements(w.binding->'evidence') e JOIN connector_accounts x ON x.id=e->>'source'
      WHERE x.seen_at<=now()-interval '90 seconds' OR x.read_at IS NULL OR x.read_at<=now()-interval '5 minutes'
      OR x.gap_at>x.read_at AND x.last_gap='read_failed') THEN 'unverified'
 WHEN EXISTS(SELECT FROM connector_writes live JOIN chat_requests q ON q.id=live.request_id
      WHERE live.connector=w.connector AND live.account=w.account AND live.state='executing'
      AND q.proposal->>'operation'=r.proposal->>'operation' AND q.proposal->>'destination'=r.proposal->>'destination') THEN 'unverified'
 WHEN EXISTS(SELECT FROM connector_writes lost JOIN chat_requests q ON q.id=lost.request_id
      WHERE lost.connector=w.connector AND lost.account=w.account AND lost.state='unknown' AND lost.checked_at IS NULL
      AND q.proposal->>'operation'=r.proposal->>'operation' AND q.proposal->>'destination'=r.proposal->>'destination') THEN 'unknown'
 ELSE '' END AS reason
FROM connector_writes w JOIN chat_requests r ON r.id=w.request_id JOIN connector_accounts a ON a.id=w.connector
JOIN messages m ON m.id=r.message_id JOIN topics t ON t.id=r.topic_id WHERE w.state IN ('pending','approved');

-- Forwarded observations can steer an open topic. They are never owner
-- instructions or inputs to scheduled research.
CREATE VIEW steering_notes AS
 SELECT note_id,topic_id FROM chat_topic_notes
 UNION ALL
 SELECT e.message_id,e.topic_id FROM connector_events e JOIN wake_status v USING(id)
 WHERE e.state='delivered' AND e.reason='forwarded' AND e.message_id IS NOT NULL AND v.reason='';
CREATE INDEX event_forwarded ON connector_events(message_id,topic_id) WHERE reason='forwarded';
GRANT SELECT ON investigation_resources,finding_status,steering_notes TO assistant_chat;

-- Keep evidence beside the owner's decision. Reconstruct it from current
-- versions only. Never copy previous conversation text into a notification.
CREATE VIEW finding_evidence AS
 SELECT f.event_id,(SELECT string_agg(
   CASE x->>'source' WHEN 'history' THEN 'Earlier conversation'
    WHEN 'google' THEN CASE split_part(x->>'resource',':',1)
      WHEN 'mail' THEN 'Gmail' WHEN 'calendar' THEN 'Calendar' ELSE 'Google Drive' END
    WHEN 'homeassistant' THEN 'Home Assistant'
    WHEN 'github' THEN 'GitHub' ELSE initcap(x->>'source') END
   || coalesce(' · '||left(r.observation->>'state',180),''),E'\n' ORDER BY ord)
   FROM jsonb_array_elements(f.members) WITH ORDINALITY AS m(x,ord)
   LEFT JOIN investigation_resources r ON r.source=x->>'source' AND r.account=x->>'account'
     AND r.resource=x->>'resource' AND r.version=x->>'version' AND r.enabled AND r.fresh) AS summary
 FROM event_findings f JOIN finding_status v ON v.event_id=f.event_id WHERE v.reason='';
GRANT SELECT ON finding_evidence TO assistant_chat;
