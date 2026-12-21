SET LOCAL search_path=assistant,public;
-- A private review has one report slot (0) and independent assignments
-- (1..4). Existing single assignments keep their previous lifecycle.
ALTER TABLE agent_jobs ADD COLUMN review_part smallint
 CHECK(review_part IS NULL OR kind='worker' AND
 ((review_part=0 AND parent_id IS NULL) OR (review_part BETWEEN 1 AND 4 AND parent_id IS NOT NULL)));
CREATE UNIQUE INDEX review_positions ON agent_jobs(parent_id,review_part) WHERE review_part>0;
