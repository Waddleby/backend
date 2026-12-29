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
GRANT EXECUTE ON FUNCTION history_floor(uuid),history_hidden_at(uuid) TO assistant_chat;

-- A call is saved after it ends. If something was forgotten meanwhile, agents
-- never see its record. The owner still does.
ALTER TABLE voice_calls ADD COLUMN forgotten boolean NOT NULL DEFAULT false;
ALTER VIEW owner_evidence RENAME TO evidence_with_forgotten_calls;
CREATE VIEW owner_evidence AS
 SELECT * FROM evidence_with_forgotten_calls x
 WHERE x.kind NOT IN ('calls','pictures') OR NOT EXISTS(SELECT FROM voice_calls c WHERE c.message_id=x.message_id AND c.forgotten);
GRANT SELECT ON owner_evidence TO assistant_chat;
