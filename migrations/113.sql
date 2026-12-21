SET LOCAL search_path=assistant,public;

-- A writing sample is private input to the introduction, never a message
-- body or a profile entry. Only unfinished setup jobs may retain it.
ALTER TABLE chat_entries ADD COLUMN setup_example text,
 ADD CONSTRAINT private_setup_example CHECK (setup_example IS NULL OR
   (private_input AND setup_role IS NOT NULL AND state IN ('queued','running')
    AND octet_length(setup_example) BETWEEN 1 AND 1024));
GRANT UPDATE(setup_example) ON chat_entries TO assistant_chat;
