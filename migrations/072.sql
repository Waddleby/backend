SET LOCAL search_path=assistant,public;

-- A completed delivery can own one waiting commitment. Retrying a receipt
-- never starts a second timer. Different messages may share a goal.
ALTER TABLE chat_commitments
 ADD COLUMN write_id uuid UNIQUE REFERENCES connector_writes(request_id),
 ADD COLUMN sent_id text NOT NULL DEFAULT '',
 ADD COLUMN reply_thread text NOT NULL DEFAULT '',
 ADD COLUMN responded boolean NOT NULL DEFAULT false;
DROP INDEX commitment_active;
CREATE UNIQUE INDEX commitment_active ON chat_commitments(topic_id,lower(title))
 WHERE state IN ('waiting','due') AND write_id IS NULL;

-- A follow-up is a second proposal. The old delivery and the current
-- commitment must still describe the same unanswered request at claim.
CREATE VIEW pending_followups AS
 SELECT c.id,c.revision,c.topic_id,c.sent_id,c.reply_thread,w.account,w.connector,w.binding,
        q.proposal->>'operation' AS operation,q.proposal->>'destination' AS destination,
        coalesce(q.proposal->>'title','') AS subject,q.proposal->>'followUp' AS draft
 FROM chat_commitments c JOIN connector_writes w ON w.request_id=c.write_id
 JOIN chat_requests q ON q.id=c.write_id
 JOIN connector_accounts a ON a.id=w.connector AND a.account=w.account
 JOIN topics t ON t.id=c.topic_id AND t.state='active'
 WHERE c.state='due' AND NOT c.responded AND w.state='completed'
 AND a.read_at>now()-interval '5 minutes' AND a.seen_at>now()-interval '90 seconds'
 AND (a.gap_at IS NULL OR a.gap_at<c.created_at)
 AND (w.connector<>'google' OR (c.reply_thread<>'' AND c.sent_id<>''))
 AND NOT EXISTS(SELECT FROM connector_events e WHERE e.connector=c.source AND e.account=c.account
    AND e.observed_at>=c.created_at AND e.resource_id<>'' AND
       (c.source='google' AND lower(e.mail_sender)=lower(c.cue)
        AND a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'thread',c.reply_thread))
        OR c.source<>'google' AND e.resource_id=c.cue AND e.resource_version<>w.resource_version))
 AND (NOT w.binding ? 'reference' OR EXISTS (SELECT FROM booking_findings f
    WHERE f.account=w.account AND f.reference=w.binding->>'reference'
    AND f.generation=(w.binding->>'generation')::bigint AND f.state='conflict'));
GRANT SELECT ON pending_followups TO assistant_chat;

ALTER VIEW approval_status RENAME TO approval_evidence;
CREATE VIEW approval_status AS
 SELECT a.request_id,a.connector,a.account,CASE
   WHEN w.binding ? 'follows' AND NOT EXISTS (
     SELECT FROM pending_followups f WHERE f.id::text=w.binding->>'follows'
        AND f.revision=(w.binding->>'revision')::bigint AND f.account=w.account AND f.connector=w.connector
   ) THEN 'changed' ELSE a.reason END AS reason
 FROM approval_evidence a JOIN connector_writes w USING(request_id);
GRANT SELECT ON approval_status TO assistant_chat;
CREATE UNIQUE INDEX one_followup ON connector_writes((binding->>'follows'),(binding->>'revision'))
 WHERE binding ? 'follows';
