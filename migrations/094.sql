SET LOCAL search_path=assistant,public;

-- A cleared topic stays unclassified until the owner opts back in.
ALTER TABLE topics
 ADD COLUMN context_area text NOT NULL DEFAULT '',
 ADD COLUMN context_role text NOT NULL DEFAULT '' CHECK (context_role IN ('','lead','contribute','follow')),
 ADD COLUMN context_state text NOT NULL DEFAULT '',
 ADD CONSTRAINT topic_context_consistent CHECK (
  (context_state IN ('','cleared') AND context_area='' AND context_role='')
  OR (NOT is_chat AND context_state IN ('suggested','confirmed') AND char_length(context_area) BETWEEN 1 AND 48));
GRANT UPDATE(context_area,context_role,context_state) ON topics TO assistant_chat;
ALTER TABLE brief_plans DROP CONSTRAINT brief_plans_sections_check,
 ADD CHECK(cardinality(sections) BETWEEN 1 AND 9),
 ADD COLUMN area text NOT NULL DEFAULT '' CHECK (char_length(area)<=48);

-- One answer can compare two areas. Revalidate every plan the agent used.
ALTER TABLE day_reads ADD COLUMN area text NOT NULL DEFAULT '' CHECK(char_length(area)<=48),
 DROP CONSTRAINT day_reads_pkey, ADD PRIMARY KEY(attempt,area);

-- Times are owner-local calendar values. Resolve the weekday before comparing
-- wall times so that daylight-saving changes do not shift a workday.
CREATE TABLE attention_settings (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 rev bigint NOT NULL DEFAULT 1,
 days text[] NOT NULL DEFAULT '{mon,tue,wed,thu,fri}',
 starts text NOT NULL DEFAULT '09:00',
 ends text NOT NULL DEFAULT '17:00',
 areas jsonb NOT NULL DEFAULT '{"work":{"mode":"work"},"personal":{"mode":"personal"},"open_source":{"mode":"personal"}}'
);
INSERT INTO attention_settings DEFAULT VALUES;
GRANT SELECT,UPDATE ON attention_settings TO assistant_chat;
CREATE FUNCTION topic_area(topic uuid) RETURNS text LANGUAGE sql STABLE AS $$
 SELECT coalesce((SELECT context_area FROM topics WHERE id=topic AND context_state='confirmed'),'')
$$;
CREATE FUNCTION attention_allowed(area text, local_at timestamp, important boolean) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT CASE cfg.areas->area->>'mode'
 WHEN 'work' THEN during
 WHEN 'personal' THEN important OR NOT during
 ELSE true END
 FROM attention_settings cfg
 CROSS JOIN LATERAL (SELECT
  (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM local_at)::integer]=ANY(cfg.days)
  AND local_at::time>=cfg.starts::time AND local_at::time<cfg.ends::time AS during) hours
$$;
ALTER TABLE brief_items ADD COLUMN area text NOT NULL DEFAULT '', ADD COLUMN important boolean NOT NULL DEFAULT false;
ALTER TABLE connector_events ADD COLUMN notice_area text NOT NULL DEFAULT '', ADD COLUMN important boolean NOT NULL DEFAULT false;
GRANT UPDATE(notice_area,important) ON connector_events TO assistant_chat;
ALTER TABLE memory_records ADD COLUMN area text NOT NULL DEFAULT '' CHECK(char_length(area)<=48);

-- Do not expose a background question until it can be delivered. First
-- visibility gets a new sync position so already-connected devices see it.
CREATE TABLE attention_waiting(message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,topic_id uuid NOT NULL REFERENCES topics);
GRANT SELECT,INSERT,DELETE ON attention_waiting TO assistant_chat;
GRANT UPDATE(seq) ON chat_entries TO assistant_chat;
