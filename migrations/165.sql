SET LOCAL search_path=assistant,public;

-- One owner message can carry several pictures. The first file keeps the ID of
-- its message. Each further picture has its own ID and follows in order.
ALTER TABLE chat_files ADD COLUMN message_id uuid, ADD COLUMN position smallint NOT NULL DEFAULT 0;
UPDATE chat_files SET message_id=id;
ALTER TABLE chat_files ALTER COLUMN message_id SET NOT NULL,
 DROP CONSTRAINT chat_files_id_fkey,
 ADD CONSTRAINT chat_files_message_id_fkey FOREIGN KEY(message_id) REFERENCES messages ON DELETE CASCADE,
 ADD CONSTRAINT chat_files_message_position UNIQUE(message_id,position),
 ADD CONSTRAINT chat_files_position_check CHECK(position BETWEEN 0 AND 5 AND (position=0)=(id=message_id) AND (position=0 OR kind='image'));
