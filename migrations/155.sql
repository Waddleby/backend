SET LOCAL search_path=assistant,public;

-- Local changes stopped asking for approval in 005. Close any card that still
-- waits, so a decision is only ever a question, a permission or a sealed write.
UPDATE chat_requests SET state='cancelled',resolved_at=now()
WHERE state='pending' AND proposal->>'tool' NOT IN ('ask_feedback','ask_permission','connector_write','booking_draft');

-- 006 and 007 hid the messages that once echoed an answer, so each history query
-- had to repeat that filter. The echoes now show as the ordinary messages they are.
ALTER TABLE chat_requests DROP COLUMN legacy_turn_id;
