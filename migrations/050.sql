SET LOCAL search_path=assistant,public;

-- Dependencies reference stable workspace IDs. A readiness check transfers
-- completion state only, never a result body from another conversation.
CREATE TABLE task_plans (
 task_id uuid PRIMARY KEY REFERENCES chat_tasks,
 mode text NOT NULL CHECK(mode IN ('manual','prepare','research')),
 detail text NOT NULL DEFAULT '' CHECK(char_length(detail)<=240),
 requires uuid[] NOT NULL DEFAULT '{}' CHECK(cardinality(requires)<=12 AND NOT (task_id=ANY(requires))),
 deadline timestamptz,
 schedule_id uuid UNIQUE REFERENCES chat_schedules,
 basis text NOT NULL DEFAULT '',
 CHECK ((mode='manual')=(detail=''))
);
GRANT SELECT, INSERT, UPDATE, DELETE ON task_plans TO assistant_chat;
CREATE VIEW plan_items AS
 SELECT id,topic_id,'task' AS kind,title,state,rev FROM chat_tasks WHERE codex_visible
 UNION ALL SELECT id,topic_id,'commitment',title,state,revision FROM chat_commitments;
CREATE VIEW plan_readiness AS
 SELECT p.*,t.topic_id,t.state,t.rev,t.updated_at,w.ready,
 t.rev::text||':'||w.versions AS current_basis,w.dependencies FROM task_plans p
 JOIN chat_tasks t ON t.id=p.task_id
 CROSS JOIN LATERAL (
  SELECT coalesce(bool_and(coalesce(i.state='done',false)),true) ready,
  coalesce(string_agg(i.id::text||'/'||i.rev::text,',' ORDER BY seq),'') versions,
  coalesce(jsonb_agg(jsonb_build_object('id',a.id,'topicId',i.topic_id,'kind',i.kind,'title',i.title,'state',i.state,'rev',i.rev) ORDER BY seq),'[]') dependencies
  FROM unnest(p.requires) WITH ORDINALITY a(id,seq) LEFT JOIN plan_items i ON i.id=a.id
 ) w;
GRANT SELECT ON plan_items,plan_readiness TO assistant_chat;
