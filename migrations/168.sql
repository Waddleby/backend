SET LOCAL search_path=assistant,public;

-- Everything that waits for the owner is a prompt. Approvals live in the
-- gateway. The older queue for external writes had no account left that could
-- use it, so what is still open there is closed and what happened stays readable.
UPDATE connector_writes SET state=CASE WHEN state='executing' THEN 'unknown' ELSE 'expired' END,changed_at=now()
 WHERE state IN ('pending','approved','executing');
UPDATE notice_decisions SET outcome='withdrawn',reason='superseded'
 WHERE released_at IS NULL AND source_id IN (SELECT request_id FROM connector_writes);
DELETE FROM brief_items WHERE source_id IN (SELECT request_id FROM connector_writes);
DELETE FROM chat_push WHERE request_id IS NOT NULL;

ALTER TABLE chat_requests DROP CONSTRAINT only_local_draft_edits,DROP CONSTRAINT chat_requests_check2;

-- Two dates for one booking are now a question. An edited draft stays under
-- "earlier", where no client reads it.
UPDATE chat_requests SET proposal=jsonb_build_object('tool','ask_feedback','source','booking',
  'detail',left('Which date is right for '||coalesce(nullif(proposal->>'status',''),'this booking')||'?',1000),
  'choices',jsonb_build_array(left('Confirmation: '||(proposal->>'confirmed'),80),left('Calendar: '||(proposal->>'calendar'),80)),
  'earlier',proposal||jsonb_strip_nulls(jsonb_build_object('title',draft_subject,'detail',draft_body)))
 WHERE proposal->>'tool'='booking_draft' AND state='pending' AND proposal->>'confirmed'<>'' AND proposal->>'calendar'<>'';

UPDATE chat_requests r SET resolved_at=coalesce(r.resolved_at,now()),answer=NULL,
 state=CASE WHEN r.state='pending' THEN 'cancelled' ELSE r.state END,
 proposal=jsonb_strip_nulls(jsonb_build_object('tool','earlier_approval',
  'title',CASE r.proposal->>'operation' WHEN 'create_email' THEN 'Send email' WHEN 'create_event' THEN 'Add event' WHEN 'create_comment' THEN 'Post comment'
   ELSE CASE r.proposal->>'tool' WHEN 'ask_permission' THEN 'Permission' WHEN 'booking_draft' THEN 'Check the booking date'
    ELSE upper(left(replace(coalesce(r.proposal->>'operation',r.proposal->>'tool'),'_',' '),1))||substr(replace(coalesce(r.proposal->>'operation',r.proposal->>'tool'),'_',' '),2) END END,
  'detail',nullif(left(concat_ws(' · ',nullif(CASE WHEN r.proposal->>'operation'='create_email' THEN 'To ' ELSE '' END||coalesce(r.proposal->>'destination',''),''),
    CASE WHEN r.proposal->>'operation' IN ('create_email','create_event') THEN nullif(r.proposal->>'title','') END),240),''),
  'destination',nullif(concat_ws(' · ',nullif(initcap(split_part(coalesce(w.connector,r.proposal->>'integration',''),'_',1)),''),nullif(w.account,'')),''),
  'status',CASE w.state WHEN 'completed' THEN 'done' WHEN 'unknown' THEN 'unknown' WHEN 'declined' THEN 'declined' WHEN 'failed' THEN 'expired' WHEN 'expired' THEN 'expired' END,
  'goal',CASE coalesce(w.state,CASE WHEN r.state='pending' THEN 'cancelled' ELSE r.state END)
   WHEN 'completed' THEN 'Done' WHEN 'unknown' THEN 'The app didn’t say if it was done' WHEN 'failed' THEN 'It couldn’t be done' WHEN 'declined' THEN 'Declined'
   WHEN 'approved' THEN 'Approved' WHEN 'answered' THEN 'Reviewed' WHEN 'expired' THEN 'Expired' ELSE 'No longer needed' END,
  'earlier',r.proposal||jsonb_strip_nulls(jsonb_build_object('answer',r.answer,'title',r.draft_subject,'detail',r.draft_body,'observed',w.observation,'before',w.before_state))))
 FROM chat_requests old LEFT JOIN connector_writes w ON w.request_id=old.id
 WHERE old.id=r.id AND r.proposal->>'tool' NOT IN ('ask_feedback','coding_question');

ALTER TABLE chat_requests DROP COLUMN draft_rev,DROP COLUMN draft_subject,DROP COLUMN draft_body,
 ADD CONSTRAINT chat_requests_selections CHECK(cardinality(selections)=0 OR state='answered' AND proposal->>'tool'='ask_feedback' AND cardinality(selections) BETWEEN 1 AND 6);

-- A repeated decision finds out what happened instead of running again. The
-- outcomes are those known for certain, without the words of an answer.
CREATE TABLE prompt_receipts(
 id uuid PRIMARY KEY,
 digest bytea NOT NULL,
 outcomes jsonb CHECK(jsonb_typeof(outcomes)='array'),
 decided_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE(outcomes) ON prompt_receipts TO assistant_chat;

CREATE OR REPLACE VIEW pending_attention AS
 SELECT 'decision'::text AS kind,r.id AS target,r.state||'/' AS basis,r.message_id,false AS approval FROM chat_requests r WHERE r.state='pending'
 UNION ALL SELECT 'commitment',id,revision::text,notice_id,false FROM chat_commitments WHERE state IN ('waiting','due')
 UNION ALL SELECT 'task',id,rev::text||'/'||state,NULL,false FROM chat_tasks WHERE state IN ('open','failed','waiting')
 UNION ALL SELECT 'skill',id,rev::text,NULL,false FROM personal_skills WHERE state='proposed'
 UNION ALL SELECT 'records',t.id,md5(string_agg(r.id::text,',' ORDER BY r.id)),NULL,false
 FROM project_records r JOIN messages m ON m.id=r.source_id CROSS JOIN topics t
 WHERE t.is_chat AND m.erased_at IS NULL AND r.status='review' AND NOT r.effects ? 'duplicate' GROUP BY t.id;

DROP VIEW booking_status;
CREATE VIEW booking_status AS
 SELECT v.request_id,f.reference,f.members,v.account,v.generation,
  CASE WHEN f.state<>'conflict' OR f.mode<>'active' OR f.generation<>v.generation OR a.account<>v.account THEN 'changed'
   WHEN EXISTS(SELECT FROM notification_preferences n WHERE n.connector='google' AND n.account=v.account AND n.choice='mute'
     AND EXISTS(SELECT FROM jsonb_array_elements(f.members) x WHERE x->>'resource'=n.subject)) THEN 'muted'
   WHEN a.seen_at<=now()-interval '1 minute' OR a.read_at<=now()-interval '5 minutes' OR a.read_at IS NULL OR a.gap_at>a.read_at AND a.last_gap='read_failed' THEN 'unverified'
   ELSE '' END AS reason
 FROM booking_reviews v JOIN booking_findings f USING(account,reference) JOIN connector_accounts a ON a.id='google';
GRANT SELECT ON booking_status TO assistant_chat;

DROP VIEW approval_status,approval_evidence,pending_followups;

-- A promise that came from a sent mail is an ordinary one now. Two with the
-- same name in one topic would collide.
UPDATE chat_commitments c SET title=left(c.title,200)||' · '||left(c.id::text,8)
 WHERE c.write_id IS NOT NULL AND c.state IN ('waiting','due') AND EXISTS(SELECT FROM chat_commitments o
  WHERE o.id<>c.id AND o.topic_id=c.topic_id AND lower(o.title)=lower(c.title) AND o.state IN ('waiting','due'));
ALTER TABLE chat_commitments DROP COLUMN write_id,DROP COLUMN sent_id,DROP COLUMN responded,
 ADD CONSTRAINT chat_commitments_also CHECK(also_source='' AND also_account='' OR also_source IN ('google','github','linear','notion')
  AND also_account<>'' AND source<>'' AND source<>also_source AND success_test<>'');
CREATE UNIQUE INDEX commitment_active ON chat_commitments(topic_id,lower(title)) WHERE state IN ('waiting','due');

ALTER TABLE chat_push DROP COLUMN request_id,ALTER COLUMN message_id SET NOT NULL,DROP CONSTRAINT chat_push_kind_check,
 ADD CONSTRAINT chat_push_kind_check CHECK(kind IN ('brief','urgent','update'));
ALTER TABLE brief_items DROP COLUMN draft;
ALTER TABLE connector_events DROP COLUMN related_owner,DROP COLUMN related_version;
ALTER TABLE connector_accounts DROP COLUMN operations;
DROP TABLE connector_writes;
