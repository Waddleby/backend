SET LOCAL search_path=assistant,public;

-- One question per stable reference and account. A change of membership is
-- a new generation, even if all surviving resources have the same revision.
CREATE TABLE booking_findings (
    account text NOT NULL,
    reference text NOT NULL,
    generation bigint NOT NULL CHECK(generation>0),
    members jsonb NOT NULL,
    state text NOT NULL CHECK(state IN ('conflict','matched','withdrawn','unverified','ambiguous')),
    mode text NOT NULL CHECK(mode IN ('shadow','active','off')),
    draft_id uuid REFERENCES chat_requests,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(account,reference)
);
CREATE INDEX finding_members ON booking_findings USING gin (members jsonb_path_ops);
GRANT SELECT,INSERT,UPDATE ON booking_findings TO assistant_chat;

-- Never grandfather in a pending action the owner did not see sealed.
ALTER TABLE connector_writes ADD COLUMN binding jsonb,
    ADD COLUMN digest text CHECK(length(digest)=64);
WITH old AS (
    UPDATE connector_writes SET state='expired',receipt_reason='review_again',changed_at=now()
    WHERE state IN ('pending','approved') RETURNING request_id
) UPDATE chat_requests SET state='cancelled',resolved_at=now()
  WHERE state='pending' AND id IN (SELECT request_id FROM old);

-- Confirmation, claim, morning release and push consult the same predicate.
-- Treat temporary loss of contact separately from changed evidence.
CREATE VIEW approval_status AS
SELECT w.request_id,w.connector,w.account,CASE
 WHEN w.digest IS NULL OR w.binding IS NULL OR a.account<>w.account OR NOT (r.proposal->>'operation'=ANY(a.operations))
   OR w.binding->>'message'<>r.message_id::text OR t.state<>'active' OR m.erased_at IS NOT NULL
   OR (w.binding->>'expires')::bigint<=extract(epoch FROM now()) THEN 'changed'
 WHEN w.binding ? 'reference' AND NOT EXISTS(
   SELECT FROM booking_findings f WHERE f.account=w.account AND f.reference=w.binding->>'reference'
   AND f.generation=(w.binding->>'generation')::bigint AND f.state='conflict' AND f.mode='active') THEN 'changed'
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
GRANT SELECT ON approval_status TO assistant_chat;
