SET LOCAL search_path=assistant,public;

-- Age orphaned content from its first unreferenced scan, even across restarts.
CREATE TABLE content_orphans (
 key text PRIMARY KEY,
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
GRANT SELECT,INSERT,DELETE ON content_orphans TO assistant_chat;
