SET LOCAL search_path = assistant, public;

ALTER TABLE chat_schedules DROP CONSTRAINT chat_schedules_kind_check,
    ADD CONSTRAINT chat_schedules_kind_check CHECK (kind IN ('reminder','followup','recurring','research'));
CREATE UNIQUE INDEX one_pending_research_per_topic ON chat_schedules(topic_id)
    WHERE kind='research' AND due_at IS NOT NULL;

CREATE TABLE chat_automation (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    initiative text NOT NULL DEFAULT 'Balanced' CHECK (initiative IN ('Quiet','Balanced','Proactive')),
    paused boolean NOT NULL DEFAULT false
);
INSERT INTO chat_automation DEFAULT VALUES;
GRANT SELECT, UPDATE(initiative,paused) ON chat_automation TO assistant_chat;
