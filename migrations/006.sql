SET LOCAL search_path = assistant, public;

-- A decision is part of the question. Its logical clock orders the continuation
-- independently of when the question first appeared in the conversation.
ALTER TABLE chat_requests
    ADD COLUMN answer text CHECK (state='answered' AND octet_length(answer) BETWEEN 1 AND 4096 OR answer IS NULL),
    ADD COLUMN response_seq bigint UNIQUE CHECK (response_seq > 0),
    ADD COLUMN legacy_turn_id uuid UNIQUE REFERENCES chat_entries(message_id);
CREATE INDEX chat_request_message ON chat_requests(message_id);
CREATE UNIQUE INDEX chat_response_anchor ON chat_requests(message_id) WHERE response_seq IS NOT NULL;
GRANT UPDATE(answer,response_seq) ON chat_requests TO assistant_chat;

-- Recover old automatic echoes only if the original idempotency receipt
-- authenticates the request ID, decision, command ID and exact answer.
-- Preserve the rows for old reply references and inference history.
WITH candidates AS (
    SELECT r.id, m.id AS turn, w.digest, root.id AS chat,
        CASE r.state WHEN 'answered' THEN 'answer' WHEN 'approved' THEN 'approve' ELSE 'decline' END AS action,
        CASE WHEN r.state='answered' THEN substr(m.body,strpos(m.body,E'”\nMy feedback: ')+length(E'”\nMy feedback: ')) END AS answer
    FROM chat_requests r JOIN topics root ON root.is_chat
    JOIN messages m ON m.topic_id=r.topic_id AND m.author='owner' AND m.created_at>=r.resolved_at
    JOIN chat_entries e ON e.message_id=m.id
    JOIN chat_work_receipts w ON w.id=m.id
    WHERE r.proposal->>'tool' IN ('ask_feedback','ask_permission')
      AND r.state IN ('answered','approved','declined')
      AND strpos(m.body,'Regarding your question “')>0
)
UPDATE chat_requests r SET answer=c.answer, legacy_turn_id=c.turn
FROM candidates c WHERE c.id=r.id AND c.digest=sha256(convert_to(format(
    '{"chatId":"%s","mode":"codex","commandId":"%s","action":"%s","target":"%s"%s}',
    c.chat,c.turn,c.action,c.id,coalesce(',"answer":'||to_json(c.answer)::text,'')), 'UTF8'));

-- Move unanswered Main Chat prompts with exactly one active linked topic.
-- Keep their request IDs so an in-flight answer still resolves the same card.
DO $$
DECLARE item record; anchor uuid; tick bigint;
BEGIN
    PERFORM head FROM sync_clock WHERE singleton FOR UPDATE;
    FOR item IN
        SELECT r.id,l.topic_id,r.proposal->>'detail' AS question
        FROM chat_requests r JOIN topics root ON root.id=r.topic_id AND root.is_chat
        JOIN chat_topic_links l ON l.message_id=r.message_id
        JOIN topics t ON t.id=l.topic_id AND t.in_workspace AND t.codex_visible AND t.state='active'
        WHERE r.state='pending' AND r.task_id IS NULL AND r.proposal->>'tool' IN ('ask_feedback','ask_permission')
          AND NOT EXISTS (SELECT FROM chat_topic_links other WHERE other.message_id=r.message_id AND other.topic_id<>l.topic_id)
        ORDER BY r.created_at,r.id
    LOOP
        INSERT INTO messages(topic_id,author,body) VALUES(item.topic_id,'assistant',item.question) RETURNING id INTO anchor;
        UPDATE sync_clock SET head=head+1 RETURNING head INTO tick;
        INSERT INTO sync_batches(seq,refs) VALUES(tick,jsonb_build_array(jsonb_build_object('kind','message','id',anchor,'rev','1')));
        INSERT INTO chat_entries(message_id,seq) VALUES(anchor,tick);
        UPDATE topics SET last_reply_seq=tick,rev=rev+1,last_activity_at=now() WHERE id=item.topic_id;
        UPDATE chat_requests SET message_id=anchor,topic_id=item.topic_id WHERE id=item.id;
    END LOOP;
END $$;
