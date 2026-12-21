SET LOCAL search_path=assistant,public;

-- Linking changes the projection only. Evidence never moves to another principal.
CREATE TABLE matter_nodes(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 connector text NOT NULL, account text NOT NULL,
 kind text NOT NULL CHECK(kind IN ('person','issue')),
 ref text NOT NULL, label text NOT NULL DEFAULT '',
 cluster uuid NOT NULL DEFAULT gen_random_uuid(),
 independent boolean NOT NULL DEFAULT false,
 rev bigint NOT NULL DEFAULT 1,
 UNIQUE(topic_id,connector,account,kind,ref)
);
CREATE INDEX matter_cluster ON matter_nodes(cluster);
CREATE TABLE matter_reports(
 event_id uuid PRIMARY KEY REFERENCES connector_events ON DELETE CASCADE,
 issue uuid REFERENCES matter_nodes ON DELETE CASCADE,
 person uuid REFERENCES matter_nodes ON DELETE CASCADE,
 phase text NOT NULL, summary text NOT NULL,
 observed timestamptz NOT NULL, duplicate boolean NOT NULL,
 CHECK(issue IS NOT NULL OR person IS NOT NULL)
);
CREATE INDEX issue_timeline ON matter_reports(issue,observed DESC);
CREATE INDEX person_timeline ON matter_reports(person,observed DESC);
CREATE TABLE matter_withdrawals(connector text PRIMARY KEY, withdrawn_at timestamptz NOT NULL);
GRANT SELECT,INSERT,UPDATE ON matter_withdrawals TO assistant_chat;
CREATE VIEW visible_reports AS
 SELECT r.*,e.topic_id,e.connector,a.display_label,e.message_id
 FROM matter_reports r JOIN connector_events e ON e.id=r.event_id
 JOIN topics t ON t.id=e.topic_id JOIN connector_accounts a ON a.id=e.connector AND a.account=e.account
 JOIN wake_preferences p ON p.id=e.id
 WHERE t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 AND NOT EXISTS(SELECT FROM matter_withdrawals w WHERE w.connector=e.connector AND w.withdrawn_at>=e.received_at)
 AND p.choice<>'mute' AND r.observed>now()-interval '90 days'
 AND (e.account NOT LIKE 'mcp:%' OR e.resource_id LIKE 'slack:%' OR EXISTS(
 SELECT FROM mcp_polls x WHERE x.connector=e.connector AND x.principal=e.account
 AND (e.resource_id NOT LIKE 'mail:%' OR x.route LIKE '%.gmail')));
GRANT SELECT,INSERT,DELETE ON matter_nodes,matter_reports TO assistant_chat;
GRANT UPDATE(label,cluster,independent,rev) ON matter_nodes TO assistant_chat;
GRANT SELECT ON visible_reports TO assistant_chat;

CREATE TABLE routine_ideas(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics ON DELETE CASCADE,
 detail text NOT NULL CHECK(char_length(detail) BETWEEN 1 AND 240),
 sources uuid[] NOT NULL CHECK(cardinality(sources) BETWEEN 2 AND 8),
 cadence text NOT NULL CHECK(cadence IN ('daily','weekly')),
 created_at timestamptz NOT NULL DEFAULT now(),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','dismissed','enabled')),
 rev bigint NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX one_idea ON routine_ideas(topic_id) WHERE state='pending';
CREATE VIEW visible_ideas AS
 SELECT i.*,t.work_rev,examples.times FROM routine_ideas i JOIN topics t ON t.id=i.topic_id
 CROSS JOIN LATERAL (SELECT array_agg(d.created_at ORDER BY d.created_at) times
 FROM dream_material d WHERE d.source=ANY(i.sources) AND d.topic_id=i.topic_id AND d.speaker='owner') examples
 WHERE (SELECT learn FROM attention_settings) AND i.state='pending' AND t.state='active' AND cardinality(examples.times)=cardinality(i.sources)
 AND NOT EXISTS(SELECT FROM chat_schedules s WHERE s.topic_id=i.topic_id AND NOT s.cancelled
 AND s.kind='recurring' AND lower(s.detail)=lower(i.detail));
GRANT SELECT,INSERT ON routine_ideas TO assistant_chat;
GRANT UPDATE(state,rev) ON routine_ideas TO assistant_chat;
GRANT SELECT ON visible_ideas TO assistant_chat;
