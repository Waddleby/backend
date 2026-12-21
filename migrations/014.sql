SET LOCAL search_path = assistant, public;

-- The durable queue is chat_entries. Wakes only accelerate polling, so
-- retiring the outbox leaves all user input and active leases intact.
DROP TRIGGER chat_input ON chat_entries;
DROP TRIGGER chat_forward ON chat_topic_notes;
DROP FUNCTION chat_wake();
DROP TABLE chat_outbox;

-- 001 created an empty schema for a queue that Tern never used. Leave any
-- pre-existing installation that actually has objects in it alone.
DO $$
BEGIN
    DROP SCHEMA IF EXISTS pgboss RESTRICT;
EXCEPTION WHEN dependent_objects_still_exist THEN
    RAISE NOTICE 'Keeping nonempty pgboss schema';
END $$;
