SET LOCAL search_path=assistant,public;

ALTER TABLE chat_schedule_runs
 ADD COLUMN search_queries text[] NOT NULL DEFAULT '{}' CHECK (cardinality(search_queries)<=24),
 ADD COLUMN source_links text[] NOT NULL DEFAULT '{}' CHECK (cardinality(source_links)<=20);
GRANT UPDATE(search_queries,source_links) ON chat_schedule_runs TO assistant_chat;

-- Only standalone HTTPS citations belong to the run. Never borrow URLs from
-- a combined brief or reconstruct old searches from the research prompt.
CREATE FUNCTION research_links(report text) RETURNS text[] LANGUAGE sql IMMUTABLE AS $$
 SELECT ARRAY(SELECT btrim(line) FROM regexp_split_to_table(report,E'[\r\n]+') WITH ORDINALITY lines(line,pos)
  WHERE btrim(line) ~ '^https://[^/@[:space:]?#]+([/?#][^[:space:]]*)?$' AND octet_length(line)<=2048
  GROUP BY btrim(line) ORDER BY min(pos) LIMIT 20)
$$;
GRANT EXECUTE ON FUNCTION research_links(text) TO assistant_chat;

UPDATE chat_schedule_runs r SET source_links=research_links(b.body)
 FROM brief_items b,chat_schedules s WHERE b.source_id=r.id AND b.kind='schedule' AND r.outcome='deferred'
 AND s.id=r.schedule_id AND s.kind='research' AND s.topic_id=b.topic_id;
UPDATE chat_schedule_runs r SET source_links=research_links(m.body)
 FROM messages m,chat_schedules s WHERE m.id=r.message_id AND m.reply_to=r.turn_id AND m.erased_at IS NULL
 AND s.id=r.schedule_id AND s.kind='research' AND s.topic_id=m.topic_id AND r.outcome='delivered';

-- Bounded execution metadata only. No model reasoning, arguments or outputs.
ALTER TABLE inference_attempts ADD COLUMN steps jsonb NOT NULL DEFAULT '[]'
 CHECK (jsonb_typeof(steps)='array' AND jsonb_array_length(steps)<=128);
