SET LOCAL search_path=assistant,public;

-- Work hours hold routine work. An important update still arrives, as it does
-- for the other timing rules. Quiet hours are checked separately.
CREATE OR REPLACE FUNCTION attention_allowed(area text, local_at timestamp, important boolean) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT CASE cfg.areas->area->>'mode'
 WHEN 'work' THEN important OR work_end(cfg,local_at) IS NOT NULL
 WHEN 'work_briefs' THEN important OR work_end(cfg,local_at) IS NOT NULL
 WHEN 'personal' THEN important OR work_end(cfg,local_at) IS NULL
 ELSE true END
 FROM attention_settings cfg
$$;
