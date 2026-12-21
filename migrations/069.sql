SET LOCAL search_path=assistant,public;

-- The effective policy belongs to the notice, even if preferences change
-- later. Store only policy labels, never an additional copy of the prompt.
ALTER TABLE notice_decisions ADD COLUMN policy jsonb NOT NULL DEFAULT '{}';
GRANT UPDATE(policy) ON notice_decisions TO assistant_chat;

-- Keep the original item separate from the reason it was presented.
-- The underlying evidence has to remain visible to open a receipt.
CREATE VIEW owner_evidence AS
WITH decisions(kind,source,topic_id,message_id,observed_at,state,title,body) AS (
 SELECT 'alerts','notice/'||n.source_id,m.topic_id,m.id,n.decided_at,n.outcome,
    coalesce(e.connector,CASE WHEN s.project_review THEN 'Project review' ELSE s.kind END,n.kind),
    concat_ws(' · ',replace(nullif(n.reason,''),'_',' '),
       'assessment '||nullif(n.policy->>'classification',''),
       'rule '||replace(nullif(n.policy->>'rule',''),'_',' '),
       'preference '||nullif(n.policy->>'preference',''),
       CASE WHEN n.policy->>'quiet'='true' THEN 'during quiet hours' END,
       CASE WHEN n.outcome='deferred' AND n.released_at IS NOT NULL THEN 'included in a brief' END,
       nullif(e.explanation,''),CASE WHEN n.outcome='deferred' AND n.released_at IS NOT NULL AND n.message_id=m.id
         THEN coalesce(r.detail,e.mail_sender,e.resource_id) ELSE left(split_part(m.body,E'\n',1),200) END)
 FROM notice_decisions n
 LEFT JOIN connector_events e ON e.id=n.source_id AND n.kind='event'
 LEFT JOIN chat_schedule_runs r ON r.id=n.source_id AND n.kind IN ('schedule','reminder')
 LEFT JOIN chat_schedules s ON s.id=r.schedule_id
 LEFT JOIN chat_requests req ON req.id=n.source_id AND n.kind IN ('approval','booking')
 -- A brief has its own delivery message in Main Chat. Follow any original
 -- topic message so its evidence is searchable only in that topic.
 JOIN messages m ON m.id=coalesce(e.message_id,r.message_id,req.message_id,n.message_id)
 WHERE n.outcome IN ('delivered','deferred') AND n.message_id IS NOT NULL
   AND (n.kind NOT IN ('schedule','reminder') OR s.topic_id=m.topic_id)
   AND (n.kind NOT IN ('approval','booking') OR req.topic_id=m.topic_id)
   AND (n.kind<>'event' OR EXISTS(SELECT FROM connector_accounts a WHERE a.id=e.connector
         AND a.account=e.account AND e.topic_id=m.topic_id))
 UNION ALL
 SELECT 'recommendations','quote/'||o.id||'/'||r.message_id,l.topic_id,r.message_id,r.observed_at,
    CASE WHEN r.message_id<>l.message_id THEN 'superseded' ELSE o.state END,l.title,
    concat_ws(' · ',o.label,r.evidence->>'tradeoff',r.evidence->>'quote',l.basis,
              r.evidence->>'availability',r.evidence->>'start',r.evidence->>'end',r.evidence->>'source')
 FROM shortlists l JOIN shortlist_options o ON o.list_id=l.id JOIN option_reports r ON r.option_id=o.id
 UNION ALL
 SELECT 'decisions','request/'||r.id,r.topic_id,r.message_id,r.resolved_at,r.state,
     'Your feedback',concat_ws(' · ',left(r.proposal->>'detail',180),left(r.answer,320))
 FROM chat_requests r WHERE r.response_seq IS NOT NULL AND r.resolved_at IS NOT NULL AND r.proposal->>'tool'='ask_feedback'
), visible AS (
 SELECT d.*,coalesce(answer.response_seq,e.seq) AS seq FROM decisions d JOIN messages m ON m.id=d.message_id
 LEFT JOIN chat_requests answer ON answer.message_id=m.id AND d.source='request/'||answer.id
 JOIN chat_entries e ON e.message_id=d.message_id JOIN topics t ON t.id=d.topic_id
 WHERE (t.is_chat OR (t.in_workspace AND t.codex_visible)) AND t.state='active'
 AND m.topic_id=d.topic_id AND m.erased_at IS NULL AND m.modality='text' AND m.call_id IS NULL
 AND NOT e.memory_command AND NOT e.private_input
 AND e.seq>coalesce((SELECT max(b.context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
                     WHERE x.is_chat OR b.chat_id=d.topic_id),0)
)
SELECT * FROM context_sources
UNION ALL
SELECT *,sha256(convert_to(jsonb_build_array(topic_id,message_id,state,title,body)::text,'UTF8')) FROM visible;
GRANT SELECT ON owner_evidence TO assistant_chat;
