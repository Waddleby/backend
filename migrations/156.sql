SET LOCAL search_path=assistant,public;

-- Every topic and task the app creates is open to Pip. codex_visible only held
-- back a few from before the first release. Nothing here is deleted. A private
-- topic leaves the workspace, so neither the app nor a model reads it. Its tasks,
-- and private tasks in other topics, are cancelled. No model sees those titles.
WITH private AS (
    UPDATE topics SET in_workspace=false,pinned=false WHERE in_workspace AND NOT codex_visible RETURNING id
), tasks AS (
    UPDATE chat_tasks SET state='cancelled',rev=rev+1
    WHERE state<>'cancelled' AND (NOT codex_visible OR topic_id IN (SELECT id FROM private))
), cards AS (
    UPDATE chat_requests SET state='cancelled',resolved_at=now()
    WHERE state='pending' AND topic_id IN (SELECT id FROM private) RETURNING id
) UPDATE connector_writes SET state='expired',receipt_reason='review_again',changed_at=now()
  WHERE state='pending' AND request_id IN (SELECT id FROM cards);

-- The views keep their columns and grants. The condition is now always true.
DO $$
DECLARE item record;
BEGIN
    FOR item IN
        SELECT DISTINCT v.oid::regclass AS name,pg_get_viewdef(v.oid) AS body
        FROM pg_depend d JOIN pg_rewrite r ON r.oid=d.objid JOIN pg_class v ON v.oid=r.ev_class
        JOIN pg_attribute a ON a.attrelid=d.refobjid AND a.attnum=d.refobjsubid
        WHERE d.classid='pg_rewrite'::regclass AND a.attname='codex_visible'
          AND a.attrelid IN ('topics'::regclass,'chat_tasks'::regclass)
    LOOP
        EXECUTE format('CREATE OR REPLACE VIEW %s AS %s',item.name,
            regexp_replace(item.body,'(\w+\.)?\mcodex_visible\M','true','g'));
    END LOOP;
END $$;

-- This fails, and undoes the migration, if anything still reads the column.
ALTER TABLE topics DROP COLUMN codex_visible;
ALTER TABLE chat_tasks DROP COLUMN codex_visible;
