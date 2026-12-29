SET LOCAL search_path=assistant,public;

-- A reply that takes long leaves its conversation, so the owner can go on
-- there. Until it ends, chat_entries.conversation is its own ID.
ALTER TABLE chat_entries ADD COLUMN moved_at timestamptz;
GRANT UPDATE(moved_at) ON chat_entries TO assistant_chat;

-- What the owner wrote for such a reply: before it moved, or passed on by Pip.
CREATE TABLE task_inputs(
 turn_id uuid NOT NULL REFERENCES messages ON DELETE CASCADE,
 message_id uuid NOT NULL REFERENCES messages ON DELETE CASCADE,
 PRIMARY KEY(turn_id,message_id)
);
GRANT SELECT,INSERT ON task_inputs TO assistant_chat;
