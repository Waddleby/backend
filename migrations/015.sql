SET LOCAL search_path = assistant, public;

-- Remember only the first memory change after a pending input. No deleted
-- note content or edit history is retained.
ALTER TABLE chat_entries ADD COLUMN steer_until bigint CHECK (steer_until >= seq);
GRANT UPDATE(steer_until) ON chat_entries TO assistant_chat;

-- Old edits could overwrite earlier boundaries. Keep pending inputs at or
-- before the last reset separate. Later inputs can use known note additions.
WITH pending AS (
    SELECT e.message_id, coalesce(r.response_seq,e.seq) AS start_seq,
           m.context_floor, m.notes
    FROM chat_entries e
    JOIN chat_memory m ON m.chat_id=e.conversation
    LEFT JOIN chat_requests r ON r.message_id=e.message_id AND r.response_seq IS NOT NULL
    WHERE e.state IN ('queued','running')
)
UPDATE chat_entries e SET steer_until=CASE
    WHEN p.start_seq<=p.context_floor THEN p.start_seq
    ELSE (SELECT min((note->>'after')::bigint)
          FROM jsonb_array_elements(p.notes) note
          WHERE (note->>'after')::bigint>=p.start_seq)
    END
FROM pending p WHERE p.message_id=e.message_id;
