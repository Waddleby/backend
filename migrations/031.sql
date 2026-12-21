SET LOCAL search_path=assistant,public;
-- Keep a reference rather than a second copy of a private calendar or issue.
ALTER TABLE connector_events ADD COLUMN evidence_service text,
 ADD COLUMN evidence_account text, ADD COLUMN evidence_key text, ADD COLUMN evidence_rev text;
GRANT UPDATE(evidence_service,evidence_account,evidence_key,evidence_rev) ON connector_events TO assistant_chat;

CREATE OR REPLACE VIEW wake_status AS
SELECT e.id,e.message_id,CASE
 WHEN a.account<>e.account OR t.state<>'active' THEN 'inactive'
 WHEN e.evidence_key IS NOT NULL AND NOT EXISTS(
   SELECT FROM connector_accounts x WHERE x.id=e.evidence_service AND x.account=e.evidence_account
   AND x.seen_at>now()-interval '90 seconds' AND x.resources @> jsonb_build_array(jsonb_build_object('id',e.evidence_key,'version',e.evidence_rev))) THEN 'unverified'
 WHEN e.resource_id='' OR e.historical THEN ''
 WHEN a.seen_at<now()-interval '90 seconds' THEN 'unverified'
 WHEN a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id,'version',e.resource_version)) THEN ''
 WHEN NOT (a.resources @> jsonb_build_array(jsonb_build_object('id',e.resource_id))) THEN 'unverified'
 ELSE 'superseded' END AS reason
FROM connector_events e JOIN connector_accounts a ON a.id=e.connector LEFT JOIN topics t ON t.id=e.topic_id;
