SET LOCAL search_path=assistant,public;

-- One price question per version of a scenario. The ordinary scheduler
-- owns the occurrence, budget, lease, recovery and notification.
CREATE TABLE scenario_checks (
 scenario_id uuid NOT NULL REFERENCES project_scenarios ON DELETE CASCADE,
 scenario_rev bigint NOT NULL,
 schedule_id uuid PRIMARY KEY REFERENCES chat_schedules,
 observed_at timestamptz,
 rate text,
 source text,
 summary text,
 UNIQUE(scenario_id,scenario_rev)
);
GRANT SELECT,INSERT,UPDATE(observed_at,rate,source,summary) ON scenario_checks TO assistant_chat;

CREATE VIEW scenario_prices AS
 SELECT q.scenario_id,q.scenario_rev,q.schedule_id,
 CASE WHEN s.cancelled OR s.superseded THEN 'cancelled'
      WHEN s.due_at IS NOT NULL THEN 'scheduled'
      WHEN r.outcome='delivered' AND q.observed_at<now()-interval '24 hours' THEN 'stale'
      WHEN r.outcome='delivered' THEN 'verified'
      WHEN r.outcome IN ('running','deferred') THEN r.outcome
      ELSE 'unverified' END AS status,
 CASE WHEN r.outcome='delivered' THEN q.rate END AS rate,
 CASE WHEN r.outcome='delivered' THEN q.source END AS source,
 CASE WHEN r.outcome='delivered' THEN q.summary END AS summary,
 CASE WHEN r.outcome='delivered' THEN date_trunc('second',q.observed_at) END AS checked
 FROM scenario_checks q JOIN chat_schedules s ON s.id=q.schedule_id
 LEFT JOIN chat_schedule_runs r ON r.schedule_id=s.id;
GRANT SELECT ON scenario_prices TO assistant_chat;
