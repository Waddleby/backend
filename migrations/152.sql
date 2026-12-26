SET LOCAL search_path=assistant,public;

-- What a conversation settled before the exchanges a prompt still contains.
-- The row is derived. covered fingerprints its messages, so a row whose
-- messages changed is ignored and rebuilt. Forgetting a note deletes it.
CREATE TABLE conversation_summaries(
 topic_id uuid PRIMARY KEY REFERENCES topics ON DELETE CASCADE,
 from_seq bigint NOT NULL,
 through_seq bigint NOT NULL CHECK(through_seq>=from_seq),
 covered text NOT NULL,
 points jsonb NOT NULL CHECK(jsonb_typeof(points)='array' AND octet_length(points::text)<=8192),
 updated_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE,DELETE ON conversation_summaries TO assistant_chat;

-- Owner messages and the replies to them. Notices, briefs and other messages
-- that Pip sent by itself stay out, along with private and withdrawn turns.
CREATE VIEW summary_material AS
 SELECT d.source,d.topic_id,d.seq,d.created_at,d.speaker,d.body
 FROM dream_material d JOIN messages m ON m.id=d.source
 WHERE d.speaker='owner' OR EXISTS(SELECT FROM messages o WHERE o.id=m.reply_to AND o.author='owner');
GRANT SELECT ON summary_material TO assistant_chat;

CREATE FUNCTION summary_covers(topic uuid, first bigint, last bigint) RETURNS text
 LANGUAGE sql STABLE SET search_path=assistant,public AS $$
 SELECT md5(coalesce(string_agg(source::text,',' ORDER BY seq,source),''))
 FROM summary_material WHERE topic_id=topic AND seq BETWEEN first AND last
$$;
GRANT EXECUTE ON FUNCTION summary_covers(uuid,bigint,bigint) TO assistant_chat;
