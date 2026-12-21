SET LOCAL search_path=assistant,public;

ALTER TABLE home_watches ADD COLUMN routine jsonb NOT NULL DEFAULT '{}',
 ADD COLUMN timers jsonb NOT NULL DEFAULT '{}', ADD COLUMN current_event uuid;
ALTER TABLE connector_events ADD COLUMN routine boolean NOT NULL DEFAULT false;
-- Preserve all existing evidence checks and their dependent approval views.
CREATE OR REPLACE VIEW wake_status AS
SELECT e.id,e.message_id,CASE
 WHEN a.account<>e.account OR t.state<>'active' THEN 'inactive'
 WHEN e.routine AND NOT EXISTS(SELECT FROM home_watches w WHERE w.id=e.watch_id AND w.account=e.account
    AND NOT w.paused AND (w.expires IS NULL OR w.expires>now()) AND w.checked>now()-interval '60 seconds'
    AND w.current_event=e.id AND a.seen_at>now()-interval '60 seconds') THEN 'superseded'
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
