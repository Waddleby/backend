SET LOCAL search_path=assistant,public;
-- Reasons are short owner excerpts, never copied from Main Chat.
ALTER TABLE project_changes
 ADD COLUMN reason text CHECK (char_length(reason) BETWEEN 1 AND 160),
 ADD COLUMN effects text[] NOT NULL DEFAULT '{}';
