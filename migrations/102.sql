SET LOCAL search_path=assistant,public;
-- Independent public research owns a schedule occurrence, not the chat.
-- Keep one ordinary conversation turn. Reservations remain under sync_clock.
DROP INDEX one_pending_research_per_topic;
DROP INDEX chat_running_by_conversation;
CREATE UNIQUE INDEX chat_running_by_conversation ON chat_entries(conversation)
 WHERE state='running' AND NOT independent_research;
