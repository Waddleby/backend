SET LOCAL search_path = assistant, public;

-- Go encoding/json/v2 emits numeric zero for rev,omitempty. Match that
-- original wire format too, leaving all previously matched cards alone.
WITH candidates AS (
    SELECT r.id, m.id AS turn, w.digest, root.id AS chat,
        CASE r.state WHEN 'answered' THEN 'answer' WHEN 'approved' THEN 'approve' ELSE 'decline' END AS action,
        CASE WHEN r.state='answered' THEN substr(m.body,strpos(m.body,E'”\nMy feedback: ')+length(E'”\nMy feedback: ')) END AS answer
    FROM chat_requests r JOIN topics root ON root.is_chat
    JOIN messages m ON m.topic_id=r.topic_id AND m.author='owner' AND m.created_at>=r.resolved_at
    JOIN chat_entries e ON e.message_id=m.id
    JOIN chat_work_receipts w ON w.id=m.id
    WHERE r.legacy_turn_id IS NULL AND r.proposal->>'tool' IN ('ask_feedback','ask_permission')
      AND r.state IN ('answered','approved','declined')
      AND strpos(m.body,'Regarding your question “')>0
)
UPDATE chat_requests r SET answer=c.answer, legacy_turn_id=c.turn
FROM candidates c WHERE c.id=r.id AND c.digest=sha256(convert_to(format(
    '{"chatId":"%s","mode":"codex","commandId":"%s","action":"%s","target":"%s","rev":0%s}',
    c.chat,c.turn,c.action,c.id,coalesce(',"answer":'||to_json(c.answer)::text,'')), 'UTF8'));
