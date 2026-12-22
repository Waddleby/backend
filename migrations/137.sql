SET LOCAL search_path=assistant,public;

-- A poll reports only the new state. Keep the state it replaced until the
-- event is assessed, then clear it with the rest of the pending text.
ALTER TABLE connector_events ADD COLUMN prior_state text NOT NULL DEFAULT '' CHECK(char_length(prior_state)<=160);
CREATE OR REPLACE FUNCTION clear_wake_sample() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  NEW.sample := NULL;
  NEW.cohort := '';
  NEW.prior_state := '';
  RETURN NEW;
END $$;

-- A polled account has no heartbeat. Its inventory stays current until the
-- next check of that stream is overdue. A brief provider error keeps the last
-- result. Disabling a source deletes its route, which withdraws it at once.
-- A pushed connector keeps its heartbeat window.
CREATE FUNCTION source_current(source text, principal text, item text, seen timestamptz, heartbeat interval) RETURNS boolean
LANGUAGE sql STABLE AS $$
 SELECT CASE WHEN principal LIKE 'mcp:%' THEN EXISTS(
   SELECT FROM mcp_polls p WHERE p.connector=source_current.source AND p.principal=source_current.principal
   AND (item NOT LIKE 'mail:%' OR p.route LIKE '%.gmail') AND (item NOT LIKE 'calendar:%' OR p.route LIKE '%.calendar')
   AND p.last_success IS NOT NULL AND p.failures<3 AND p.next_check>now()-interval '2 minutes')
 ELSE coalesce(seen>now()-heartbeat,false) END
$$;
GRANT EXECUTE ON FUNCTION source_current(text,text,text,timestamptz,interval) TO assistant_chat;

CREATE OR REPLACE VIEW wake_status AS
SELECT e.id,e.message_id,CASE
 WHEN a.account<>e.account OR t.state<>'active' THEN 'inactive'
 WHEN e.routine AND NOT EXISTS(SELECT FROM home_watches w WHERE w.id=e.watch_id AND w.account=e.account
    AND NOT w.paused AND (w.expires IS NULL OR w.expires>now()) AND w.checked>now()-interval '60 seconds'
    AND w.current_event=e.id AND a.seen_at>now()-interval '60 seconds') THEN 'superseded'
 WHEN f.reason<>'' THEN f.reason
 WHEN e.evidence_key IS NOT NULL AND NOT EXISTS(
   SELECT FROM connector_accounts x WHERE x.id=e.evidence_service AND x.account=e.evidence_account
   AND source_current(x.id,x.account,e.evidence_key,x.seen_at,interval '90 seconds')
   AND x.resources @> jsonb_build_array(jsonb_build_object('id',e.evidence_key,'version',e.evidence_rev))) THEN 'unverified'
 WHEN e.resource_id='' OR e.historical THEN ''
 WHEN NOT source_current(a.id,a.account,e.resource_id,a.seen_at,interval '90 seconds') THEN 'unverified'
 -- A received message never changes. Polling keeps only a recent window.
 WHEN a.account LIKE 'mcp:%' AND e.resource_id LIKE 'mail:%' THEN ''
 WHEN a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version)) THEN ''
 WHEN NOT (a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id))) THEN 'unverified'
 ELSE 'superseded' END AS reason
FROM connector_events e JOIN connector_accounts a ON a.id=e.connector LEFT JOIN topics t ON t.id=e.topic_id
LEFT JOIN finding_status f ON f.event_id=e.id;

-- Gateway accounts carry a slot suffix. Offer their local summaries to an
-- investigation, including travel and day context. Polled Home Assistant has
-- no useful summary and chat streams are not an inventory.
CREATE OR REPLACE VIEW investigation_resources AS
 SELECT a.id AS source,a.account,r->>'id' AS resource,r->>'version' AS version,
    NOT (coalesce((r->>'excluded')::boolean,false) OR coalesce((r->'booking'->>'excluded')::boolean,false)
      OR EXISTS(SELECT FROM notification_preferences p WHERE p.connector=a.id AND p.account=a.account AND p.choice='mute'
        AND (p.subject=r->>'id' OR a.id ~ '^google(_[0-9a-f]{16})?$' AND r->>'id' LIKE 'mail:%' AND p.subject='from:'||split_part(r->>'state',' · ',1)))) AS enabled,
    source_current(a.id,a.account,r->>'id',a.seen_at,interval '60 seconds')
      AND (a.account LIKE 'mcp:%' OR coalesce(a.read_at>now()-interval '5 minutes',false))
      AND NOT (a.last_gap='read_failed' AND coalesce(a.gap_at>a.read_at,false)) AS fresh,
    r AS observation
 FROM connector_accounts a CROSS JOIN LATERAL jsonb_array_elements(a.resources) r
 WHERE a.id ~ '^(homeassistant|(google|github|linear|notion|sbb|weather|maps|holidays)(_[0-9a-f]{16})?)$' AND coalesce(r->>'version','')<>'';

CREATE OR REPLACE VIEW finding_status AS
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
   WHERE NOT source_current(a.id,a.account,x->>'resource',a.seen_at,interval '60 seconds')
    OR a.account NOT LIKE 'mcp:%' AND (a.read_at IS NULL OR a.read_at<=now()-interval '5 minutes')
    OR (a.last_gap='read_failed' AND a.gap_at>a.read_at)) THEN 'unverified'
 ELSE '' END AS reason
 FROM event_findings f JOIN connector_events e ON e.id=f.event_id;
