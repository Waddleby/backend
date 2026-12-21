SET LOCAL search_path = assistant, public;
ALTER TABLE chat_schedules ADD COLUMN research_parts text[] NOT NULL DEFAULT '{}'
 CHECK (cardinality(research_parts) IN (0,2,3,4) AND (kind='research' OR cardinality(research_parts)=0));
ALTER TABLE chat_schedule_runs ADD COLUMN reserved smallint NOT NULL DEFAULT 1 CHECK(reserved BETWEEN 1 AND 5),
 ADD COLUMN finished_parts smallint NOT NULL DEFAULT 0 CHECK(finished_parts>=0 AND finished_parts<reserved);
GRANT UPDATE(research_parts) ON chat_schedules TO assistant_chat;
GRANT UPDATE(finished_parts) ON chat_schedule_runs TO assistant_chat;
