SET LOCAL search_path=assistant,public;

-- One versioned input per project. Totals and split amounts are computed
-- from the current lines, never persisted as a second balance.
ALTER TABLE topics ADD COLUMN cost_plan jsonb NOT NULL
 DEFAULT '{"people":1,"rev":1,"items":[]}'
 CHECK(jsonb_typeof(cost_plan->'items')='array' AND
       (cost_plan->>'people')::integer BETWEEN 1 AND 10000 AND
       (cost_plan->>'rev')::bigint>0);
GRANT UPDATE(cost_plan) ON topics TO assistant_chat;
