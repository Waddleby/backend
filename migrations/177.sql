SET LOCAL search_path=assistant,public;

-- Rewording a note keeps the conversation. corrected_at tells Pip which
-- messages may state the old version. reach names the notebooks that earlier
-- wording had reached, so that forgetting the note later hides those too.
-- context_floor stays as it is. Nothing records whether an edit or an erasure
-- set it, so messages hidden before this migration stay hidden.
ALTER TABLE memory_records
 ADD COLUMN corrected_at timestamptz,
 ADD COLUMN reach uuid[] NOT NULL DEFAULT '{}';

-- Declining a guess hides nothing. Its sources only stop supporting the same
-- kind of suggestion. Keep opaque identities, never the declined text.
CREATE TABLE memory_declined (source uuid PRIMARY KEY);
GRANT SELECT,INSERT ON memory_declined TO assistant_chat;

-- Work in progress, private workers and spoken lines have a time and no
-- position in the conversation. Unset until something is forgotten.
ALTER TABLE chat_memory ADD COLUMN hidden_at timestamptz;
GRANT UPDATE(hidden_at) ON chat_memory TO assistant_chat;

-- The boundary of a conversation is its own or the global one, whichever is later.
CREATE FUNCTION history_floor(topic uuid) RETURNS bigint
 LANGUAGE sql STABLE SET search_path=assistant,public AS $$
 SELECT coalesce(max(b.context_floor),0) FROM chat_memory b JOIN topics t ON t.id=b.chat_id WHERE t.is_chat OR t.id=topic
$$;
CREATE FUNCTION history_hidden_at(topic uuid) RETURNS timestamptz
 LANGUAGE sql STABLE SET search_path=assistant,public AS $$
 SELECT max(b.hidden_at) FROM chat_memory b JOIN topics t ON t.id=b.chat_id WHERE t.is_chat OR t.id=topic
$$;
-- The one definition of a message that agents may still use. What a turn wrote
-- belongs to its message. A message that rests on hidden input is private.
CREATE FUNCTION agent_sees(message uuid) RETURNS boolean
 LANGUAGE sql STABLE SET search_path=assistant,public AS $$
 SELECT EXISTS(SELECT FROM chat_entries e JOIN messages m ON m.id=e.message_id WHERE e.message_id=message
  AND m.erased_at IS NULL AND NOT e.private_input AND NOT e.memory_command AND e.seq>history_floor(m.topic_id))
$$;
GRANT EXECUTE ON FUNCTION history_floor(uuid),history_hidden_at(uuid),agent_sees(uuid) TO assistant_chat;

-- A call is saved after it ends. If something was forgotten meanwhile, agents
-- never see its record. The owner still does.
ALTER TABLE voice_calls ADD COLUMN forgotten boolean NOT NULL DEFAULT false;
ALTER VIEW owner_evidence RENAME TO evidence_with_forgotten_calls;
CREATE VIEW owner_evidence AS
 SELECT * FROM evidence_with_forgotten_calls x
 WHERE x.kind NOT IN ('calls','pictures') OR NOT EXISTS(SELECT FROM voice_calls c WHERE c.message_id=x.message_id AND c.forgotten);
GRANT SELECT ON owner_evidence TO assistant_chat;

-- The relationships of a project checked only the boundary. The record of a
-- call is always private, and its promises belong here all the same.
DO $$
DECLARE
 old text := pg_get_viewdef('knowledge_edges'::regclass);
 new text := replace(old,'e.seq > a.floor','e.seq > a.floor AND (NOT e.private_input
  OR EXISTS(SELECT FROM voice_calls c WHERE c.message_id=e.message_id AND NOT c.forgotten))');
BEGIN
 IF new=old THEN RAISE EXCEPTION 'knowledge_edges has no boundary to extend'; END IF;
 EXECUTE 'CREATE OR REPLACE VIEW knowledge_edges AS '||new;
END $$;
