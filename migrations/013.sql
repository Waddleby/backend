SET LOCAL search_path = assistant, public;

-- Derive the lease key from the message, including legacy in-flight work.
ALTER TABLE chat_entries ADD COLUMN conversation uuid REFERENCES topics;
UPDATE chat_entries e SET conversation=m.topic_id FROM messages m WHERE m.id=e.message_id;
ALTER TABLE chat_entries ALTER COLUMN conversation SET NOT NULL;
DROP INDEX chat_one_running;
CREATE UNIQUE INDEX chat_running_by_conversation ON chat_entries(conversation) WHERE state='running';
CREATE INDEX chat_pending_by_conversation ON chat_entries(conversation,seq) WHERE state='queued';
ALTER TABLE chat_entries ADD COLUMN steered_into uuid REFERENCES chat_entries(message_id);
CREATE INDEX chat_steered ON chat_entries(steered_into) WHERE steered_into IS NOT NULL;
GRANT UPDATE(steered_into) ON chat_entries TO assistant_chat;

-- Only wake references are published. The original message never leaves SQL here.
CREATE TABLE chat_outbox (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    input_id uuid NOT NULL REFERENCES chat_entries(message_id),
    created_at timestamptz NOT NULL DEFAULT now()
);
GRANT INSERT,SELECT,DELETE ON chat_outbox TO assistant_chat;
CREATE FUNCTION chat_bind_conversation() RETURNS trigger LANGUAGE plpgsql SET search_path=assistant,pg_catalog AS $$
BEGIN
  SELECT topic_id INTO STRICT NEW.conversation FROM messages WHERE id=NEW.message_id;
  RETURN NEW;
END $$;
CREATE TRIGGER chat_bind BEFORE INSERT ON chat_entries FOR EACH ROW EXECUTE FUNCTION chat_bind_conversation();
CREATE FUNCTION chat_wake() RETURNS trigger LANGUAGE plpgsql SET search_path=assistant,pg_catalog AS $$
BEGIN
  IF TG_TABLE_NAME='chat_topic_notes' THEN
    INSERT INTO chat_outbox(input_id) VALUES(NEW.note_id);
  ELSIF NEW.state='queued' THEN
    INSERT INTO chat_outbox(input_id) VALUES(NEW.message_id);
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER chat_input AFTER INSERT OR UPDATE OF state ON chat_entries FOR EACH ROW EXECUTE FUNCTION chat_wake();
CREATE TRIGGER chat_forward AFTER INSERT ON chat_topic_notes FOR EACH ROW EXECUTE FUNCTION chat_wake();
INSERT INTO chat_outbox(input_id) SELECT message_id FROM chat_entries WHERE state='queued';
