SET LOCAL search_path=assistant,public;

-- The result of a job is a message in the conversation. It links to what happened.
ALTER TABLE browser_messages ADD COLUMN message_id uuid REFERENCES messages;
UPDATE browser_messages b SET message_id=(SELECT m.id FROM messages m JOIN browser_runs r ON r.topic_id=m.topic_id
 WHERE r.id=b.run_id AND m.author='assistant' AND m.body=b.body AND m.created_at BETWEEN b.at-interval '5 seconds' AND b.at+interval '5 seconds' ORDER BY m.created_at LIMIT 1)
 WHERE author='pip';
-- Results from before a job had its own thread.
INSERT INTO browser_messages(run_id,author,body,at,message_id)
 SELECT DISTINCT ON (r.id) r.id,'pip',r.report,m.created_at,m.id FROM browser_runs r JOIN messages m ON m.topic_id=r.topic_id AND m.author='assistant' AND m.body=r.report
 WHERE r.state IN ('done','failed') AND r.report<>'' AND NOT EXISTS(SELECT FROM browser_messages b WHERE b.message_id=m.id) ORDER BY r.id,m.created_at DESC;
CREATE UNIQUE INDEX browser_results ON browser_messages(message_id) WHERE message_id IS NOT NULL;
