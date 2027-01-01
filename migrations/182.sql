SET LOCAL search_path=assistant,public;

-- Private workers and grouped private reviews are gone. Stop what still ran for
-- them, then drop their jobs, reports and messages to each other.
UPDATE chat_requests SET state='cancelled',resolved_at=now() WHERE state='pending'
 AND message_id IN(SELECT question_id FROM agent_callbacks);
UPDATE chat_entries SET state='failed',claimed_at=NULL WHERE state IN ('queued','running')
 AND message_id IN(SELECT message_id FROM agent_callbacks);
-- Such a notice never reached a later prompt unless the owner answered it there.
UPDATE chat_entries e SET private_input=true FROM agent_callbacks c WHERE c.message_id=e.message_id
 AND NOT EXISTS(SELECT FROM chat_entries s JOIN messages m ON m.id=s.message_id WHERE s.steered_into=e.message_id AND m.author='owner');
-- The sessions of finished jobs stay readable.
UPDATE browser_runs SET state='stopped',waits_for='',question=NULL,form=NULL,claimed_at=NULL,step='Stopped',rev=rev+1,updated_at=now()
 WHERE asker='worker' AND state IN ('queued','running','waiting');

DROP TABLE report_reads,agent_callbacks,agent_signals;
DELETE FROM agent_jobs WHERE kind='worker';
ALTER TABLE agent_jobs DROP COLUMN parent_id,DROP COLUMN depth,DROP COLUMN review_part,
 DROP COLUMN routing_label,DROP COLUMN section,DROP COLUMN fact,
 ADD CONSTRAINT agent_jobs_refs_check CHECK(cardinality(refs)<=3),
 DROP CONSTRAINT agent_jobs_kind_check,
 ADD CONSTRAINT agent_jobs_kind_check CHECK(kind IN ('reflection','morning','meeting','preparation'));
