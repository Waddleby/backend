SET LOCAL search_path=assistant,public;

-- How likely the scorer's side is right, quiet or not, and whether anything but that
-- kept the event from being dropped. Older votes have no score.
ALTER TABLE connector_events ADD COLUMN triage_confidence double precision CHECK(triage_confidence BETWEEN 0 AND 1),
 ADD COLUMN triage_eligible boolean NOT NULL DEFAULT false,
-- What an update may do when it arrives in the middle of a conversation.
 ADD COLUMN busy_action text NOT NULL DEFAULT '' CHECK(busy_action IN ('','interrupt','queue','note'));
GRANT UPDATE(triage_confidence,triage_eligible,busy_action) ON connector_events TO assistant_chat;

-- An update that interrupts a reply also reaches the running turn, as data. The
-- owner has seen it by then, so a later change to its source does not remove it.
CREATE OR REPLACE VIEW steering_notes AS
 SELECT note_id,topic_id FROM chat_topic_notes
 UNION ALL
 SELECT e.message_id,e.topic_id FROM connector_events e JOIN wake_status v USING(id)
 WHERE e.state='delivered' AND e.reason='forwarded' AND e.message_id IS NOT NULL AND v.reason=''
 UNION ALL
 SELECT message_id,topic_id FROM connector_events
 WHERE state='delivered' AND reason='interrupted' AND message_id IS NOT NULL;
CREATE INDEX event_interrupted ON connector_events(message_id,topic_id) WHERE reason='interrupted';
CREATE INDEX event_arrived ON connector_events(received_at) WHERE reason IN ('interrupted','noted');
