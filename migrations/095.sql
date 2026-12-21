SET LOCAL search_path=assistant,public;

-- The second account is fixed when the owner requests the watch. A reply
-- to a connector write always remains tied to its original account/thread.
ALTER TABLE chat_commitments
 ADD COLUMN also_source text NOT NULL DEFAULT '',
 ADD COLUMN also_account text NOT NULL DEFAULT '',
 ADD CHECK ((also_source='' AND also_account='') OR
   (also_source IN ('google','github','linear','notion') AND also_account<>''
    AND source<>'' AND source<>also_source AND write_id IS NULL AND success_test<>''));

-- One clock for both prompt context and enforcement. A null ending
-- means the owner is currently outside the configured work interval.
CREATE FUNCTION work_end(cfg attention_settings, local_at timestamp) RETURNS text LANGUAGE sql IMMUTABLE AS $$
 SELECT cfg.ends WHERE
  (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM local_at)::integer]=ANY(cfg.days)
  AND local_at::time>=cfg.starts::time AND local_at::time<cfg.ends::time
$$;

CREATE OR REPLACE FUNCTION attention_allowed(area text, local_at timestamp, important boolean) RETURNS boolean LANGUAGE sql STABLE AS $$
 SELECT CASE cfg.areas->area->>'mode'
 WHEN 'work' THEN work_end(cfg,local_at) IS NOT NULL
 WHEN 'personal' THEN important OR work_end(cfg,local_at) IS NULL
 ELSE true END
 FROM attention_settings cfg
$$;
