SET LOCAL search_path=assistant,public;

-- A call is a conversation of its own. Its requests keep their topic, so the
-- work they start lands where the call began, but they no longer share a turn
-- or a history with what is typed there. The key is the ID of the later call
-- record, which does not exist while the call runs.
ALTER TABLE chat_entries DROP CONSTRAINT chat_entries_conversation_fkey;
GRANT UPDATE(conversation) ON chat_entries TO assistant_chat;
CREATE OR REPLACE FUNCTION chat_bind_conversation() RETURNS trigger LANGUAGE plpgsql SET search_path=assistant,pg_catalog AS $$
BEGIN
  -- An answer belongs to the conversation that asked.
  SELECT coalesce(parent.conversation,m.topic_id) INTO STRICT NEW.conversation FROM messages m
   LEFT JOIN messages asked ON asked.id=m.reply_to AND asked.topic_id=m.topic_id
   LEFT JOIN chat_entries parent ON parent.message_id=asked.id
   WHERE m.id=NEW.message_id;
  RETURN NEW;
END $$;
UPDATE chat_entries SET conversation=voice_call WHERE voice_call IS NOT NULL;
UPDATE chat_entries e SET conversation=parent.conversation FROM messages m
 JOIN messages asked ON asked.id=m.reply_to AND asked.topic_id=m.topic_id
 JOIN chat_entries parent ON parent.message_id=asked.id
 WHERE e.message_id=m.id AND parent.voice_call IS NOT NULL;

-- What both sides said before a spoken request. A short "yes" means nothing
-- without the question. The full transcript arrives with the call record.
CREATE TABLE spoken_context(
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 lines jsonb NOT NULL CHECK(jsonb_typeof(lines)='array' AND octet_length(lines::text)<=16384),
 created_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,DELETE ON spoken_context TO assistant_chat;

-- Calls the server takes part in. A row lasts as long as the call.
CREATE TABLE live_calls(
 id uuid PRIMARY KEY,
 topic_id uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 session text NOT NULL CHECK(octet_length(session) BETWEEN 1 AND 256),
 started_at timestamptz NOT NULL DEFAULT now(),
 seen_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE,DELETE ON live_calls TO assistant_chat;

-- Each finished turn is told once, also after the server restarts.
CREATE TABLE told_in_call(
 turn_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 told_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,DELETE ON told_in_call TO assistant_chat;

-- The recap covers a call. Its single requests stay out of the summary of the chat.
CREATE OR REPLACE VIEW summary_material AS
 SELECT d.source,d.topic_id,d.seq,d.created_at,d.speaker,d.body
 FROM dream_material d JOIN messages m ON m.id=d.source JOIN chat_entries e ON e.message_id=m.id
 WHERE (d.speaker='owner' OR EXISTS(SELECT FROM messages o WHERE o.id=m.reply_to AND o.author='owner'))
 AND e.conversation=m.topic_id;
