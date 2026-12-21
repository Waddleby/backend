SET LOCAL search_path=assistant,public;

-- Only pending actions need arguments. Outcomes retain a small display receipt.
CREATE TABLE gateway_receipts(
 id uuid PRIMARY KEY,
 state text NOT NULL,
 payload bytea NOT NULL,
 expires timestamptz NOT NULL
);
GRANT SELECT,INSERT,UPDATE,DELETE ON gateway_receipts TO assistant_chat;
ALTER TABLE push_attempts ADD COLUMN review_device uuid;
CREATE UNIQUE INDEX one_group_alert ON push_attempts(notice_id,review_device)
 WHERE review_device IS NOT NULL AND outcome<>'retry';


-- Source references stay bound to a topic and a specific provider grant.
-- Keep the chat pointer, never a second copy of mail or transcript text.
CREATE TABLE commitment_sources(
 commitment uuid REFERENCES chat_commitments ON DELETE CASCADE,
 message uuid REFERENCES messages ON DELETE CASCADE,
 kind text NOT NULL, ref text NOT NULL, event uuid,
 PRIMARY KEY(commitment,message,kind,ref)
);
CREATE TABLE commitment_choices(
 commitment uuid REFERENCES chat_commitments ON DELETE CASCADE,
 assignment text NOT NULL, linked boolean NOT NULL,
 PRIMARY KEY(commitment,assignment)
);
CREATE UNIQUE INDEX assignment_owner ON commitment_choices(assignment) WHERE linked;
CREATE TABLE commitment_merges(
 child uuid PRIMARY KEY REFERENCES chat_commitments ON DELETE CASCADE,
 parent uuid NOT NULL REFERENCES chat_commitments ON DELETE CASCADE,
 prior text NOT NULL, child_rev bigint NOT NULL,
 CHECK(child<>parent)
);
GRANT SELECT,INSERT,DELETE ON commitment_sources,commitment_choices,commitment_merges TO assistant_chat;
GRANT UPDATE(linked) ON commitment_choices TO assistant_chat;
CREATE VIEW recent_assignments AS
 SELECT md5(p.route||'/'||p.principal||'/'||a.key) id, a.value->>'title' title,a.value->>'due' due,
 a.value->>'ref' ref,
 concat_ws(' · ',CASE WHEN p.route LIKE '%.tasks' THEN 'Google Tasks' WHEN p.connector LIKE 'github_%' THEN 'GitHub' ELSE 'Linear' END,nullif(c.display_label,'')) AS source
 FROM mcp_polls p JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
 CROSS JOIN LATERAL jsonb_each(p.assignments) a
 WHERE p.last_success>now()-interval '24 hours' AND p.failures=0 AND (a.value->>'seen')::timestamptz>now()-interval '14 days';

CREATE VIEW commitment_assignments AS
 WITH candidates AS (
 SELECT DISTINCT a.id,c.id AS commitment
 FROM recent_assignments a JOIN commitment_sources s ON a.ref=s.ref
 JOIN chat_commitments c ON c.id=s.commitment JOIN messages m ON m.id=s.message
 WHERE c.state IN ('waiting','due') AND m.erased_at IS NULL AND strpos(a.ref,'/')>0
 AND NOT EXISTS(SELECT FROM commitment_choices k WHERE k.assignment=a.id AND (k.linked OR k.commitment=c.id))
 ), certain AS (
 SELECT id,min(commitment::text)::uuid AS commitment FROM candidates GROUP BY id HAVING count(*)=1
 UNION ALL
 SELECT k.assignment,k.commitment FROM commitment_choices k JOIN chat_commitments c ON c.id=k.commitment WHERE linked AND c.state IN ('waiting','due')
 )
 SELECT a.*,x.commitment FROM recent_assignments a LEFT JOIN certain x USING(id);
GRANT SELECT ON recent_assignments,commitment_assignments TO assistant_chat;

