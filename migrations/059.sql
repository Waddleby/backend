SET LOCAL search_path=assistant,public;

-- Only the intended changes are stored. Every comparison is evaluated
-- against the project's current costs and requirements.
CREATE TABLE project_scenarios (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 message_id uuid REFERENCES messages,
 rev bigint NOT NULL DEFAULT 1,
 plan jsonb NOT NULL,
 budget_rev bigint NOT NULL,
 limits_rev bigint NOT NULL,
 changed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX scenario_name ON project_scenarios(topic_id,lower(plan->>'title'));
GRANT SELECT,INSERT,UPDATE,DELETE ON project_scenarios TO assistant_chat;
