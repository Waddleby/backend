SET LOCAL search_path=assistant,public;

-- Retain the date and classification, never a second calendar or prompt.
CREATE TABLE day_context (
 day date PRIMARY KEY,
 owner_mode text CHECK(owner_mode IN ('work','busy','off','vacation','travel')),
 inferred text CHECK(inferred IN ('ordinary','busy','off','vacation','travel')),
 evidence text,
 valid_until timestamptz
);
GRANT SELECT,INSERT,UPDATE,DELETE ON day_context TO assistant_chat;
ALTER TABLE brief_items ADD COLUMN routine_work boolean NOT NULL DEFAULT false;

-- An owner correction lasts through the local date. Calendar inferences
-- require regular confirmation that their supporting observations remain fresh.
CREATE FUNCTION day_mode(local_at timestamp) RETURNS text LANGUAGE sql STABLE AS $$
 SELECT coalesce(d.owner_mode,
   CASE WHEN d.valid_until>now() AND d.inferred<>'ordinary' THEN d.inferred END,
   CASE WHEN a.hours_set AND NOT ((ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM local_at)::int]=ANY(a.days)) THEN 'off'
        WHEN NOT a.hours_set AND extract(isodow FROM local_at)>5 THEN 'weekend'
        WHEN EXISTS (SELECT FROM day_context prev WHERE prev.day BETWEEN local_at::date-4 AND local_at::date-1
           AND coalesce(prev.owner_mode,prev.inferred)='vacation'
           AND NOT EXISTS (SELECT FROM generate_series(1,local_at::date-prev.day-1) n
             WHERE (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM prev.day+n)::int]=ANY(a.days)
             AND NOT EXISTS(SELECT FROM day_context p WHERE p.day=prev.day+n AND coalesce(p.owner_mode,p.inferred) IN ('vacation','off'))))
           THEN 'returning'
        WHEN a.hours_set THEN 'work' ELSE 'ordinary' END)
 FROM attention_settings a LEFT JOIN day_context d ON d.day=local_at::date
$$;
GRANT EXECUTE ON FUNCTION day_mode(timestamp) TO assistant_chat;

-- Re-evaluate the effective area and owner override when draining the inbox.
CREATE FUNCTION brief_allowed(b brief_items, local_at timestamp) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT attention_allowed(a,local_at,b.important) AND
   (NOT b.routine_work OR b.important OR a<>'work' OR day_mode(local_at) NOT IN ('vacation','off','weekend'))
 FROM (SELECT notice_delivery_area(b.source_id,b.topic_id,b.area) AS a) selected
$$;
GRANT EXECUTE ON FUNCTION brief_allowed(brief_items,timestamp) TO assistant_chat;
