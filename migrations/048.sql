SET LOCAL search_path=assistant,public;

-- Named associations never confer provider access. An empty connector is
-- an owner-only alias. Provider matches include the connected principal.
CREATE TABLE context_links (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics, kind text NOT NULL CHECK(kind IN ('person','place','project')),
 title text NOT NULL CHECK(char_length(title) BETWEEN 1 AND 100),
 reference text NOT NULL CHECK(char_length(reference) BETWEEN 3 AND 160),
 connector text NOT NULL DEFAULT '', account text NOT NULL DEFAULT '',
 CHECK ((connector='')=(account='')),
 origin uuid REFERENCES messages, revision bigint NOT NULL DEFAULT 1,
 changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX context_link_identity ON context_links(topic_id,kind,lower(title),connector,account,lower(reference));
CREATE INDEX context_link_source ON context_links(connector,account,lower(reference));
GRANT SELECT,INSERT,DELETE,UPDATE(title,reference,revision,changed_at) ON context_links TO assistant_chat;
CREATE VIEW active_context_links AS SELECT l.* FROM context_links l
 JOIN topics t ON t.id=l.topic_id AND t.state='active' AND (t.is_chat OR t.in_workspace AND t.codex_visible)
 WHERE l.connector='' OR EXISTS(SELECT FROM connector_accounts a WHERE a.id=l.connector AND a.account=l.account);
GRANT SELECT ON active_context_links TO assistant_chat;
