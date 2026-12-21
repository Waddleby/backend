SET LOCAL search_path=assistant,public;
-- Exactly one continuation for a settled set of reviews. No arguments,
-- provider credentials or raw provider results are retained here.
CREATE TABLE review_returns (
 origin uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 message_id uuid UNIQUE NOT NULL REFERENCES chat_entries ON DELETE CASCADE,
 depth int NOT NULL CHECK(depth BETWEEN 1 AND 3)
);
GRANT SELECT,INSERT ON review_returns TO assistant_chat;

-- Derived from confirmed settings links. Never grant access based on a cluster.
CREATE TABLE people_projection (
 connector text NOT NULL, principal text NOT NULL, reference text NOT NULL,
 person text NOT NULL, label text NOT NULL,
 PRIMARY KEY(connector,principal,reference)
);
GRANT SELECT,INSERT,DELETE ON people_projection TO assistant_chat;
CREATE VIEW known_nodes AS
 SELECT n.id,n.topic_id,n.kind,n.connector,n.account,n.ref,n.rev,n.independent,
 coalesce(nullif(n.label,''),p.label,'') AS label,
 CASE WHEN p.person IS NOT NULL AND NOT EXISTS (SELECT FROM matter_nodes m WHERE m.cluster=n.cluster AND m.id<>n.id)
 THEN md5(p.person||n.topic_id::text)::uuid ELSE n.cluster END AS cluster,
 p.person IS NOT NULL AS linked
 FROM matter_nodes n LEFT JOIN people_projection p ON n.kind='person' AND NOT n.independent AND
 p.connector=n.connector AND p.principal=n.account AND lower(n.ref)=p.reference;
GRANT SELECT ON known_nodes TO assistant_chat;


-- Deleting the authorized poll removes its open work too.
ALTER TABLE mcp_polls ADD COLUMN assignments jsonb NOT NULL DEFAULT '{}';

-- The library can classify a saved app without reading its private source.
ALTER TABLE chat_documents ADD COLUMN is_program boolean NOT NULL DEFAULT false;
GRANT UPDATE(is_program) ON chat_documents TO assistant_chat;
UPDATE chat_documents d SET is_program=true FROM program_runs p WHERE p.document_id=d.id AND p.edition=d.rev;

