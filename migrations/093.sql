SET LOCAL search_path=assistant,public;
ALTER TABLE brief_plans
 DROP CONSTRAINT brief_plans_sections_check,
 ADD CHECK(cardinality(sections) BETWEEN 1 AND 8),
 ADD COLUMN trigger_kind text NOT NULL DEFAULT 'schedule' CHECK(trigger_kind IN ('schedule','change','meeting')),
 ADD COLUMN gate text NOT NULL DEFAULT '' CHECK(gate IN ('','decision','deadline','task','calendar')),
 ADD COLUMN focus text NOT NULL DEFAULT '' CHECK (char_length(focus)<=240),
 ADD COLUMN delivery text NOT NULL DEFAULT 'changes' CHECK (delivery IN ('changes','always')),
 ADD COLUMN seen text[] NOT NULL DEFAULT '{}',
 ADD COLUMN reviewed_at timestamptz,
 ADD COLUMN delivered_at timestamptz,
 ADD COLUMN outcome text NOT NULL DEFAULT '',
 ADD COLUMN planner text NOT NULL DEFAULT '',
 ADD COLUMN check_after timestamptz;
