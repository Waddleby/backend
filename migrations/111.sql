SET LOCAL search_path=assistant,public;

-- The same display label can refer to several services or successive grants.
-- An explicit blank area keeps a mixed account unclassified.
CREATE TABLE mcp_area_choices (
 route text NOT NULL, principal text NOT NULL,
 area text NOT NULL CHECK (char_length(area)<=48),
 PRIMARY KEY(route,principal)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON mcp_area_choices TO assistant_chat;

CREATE FUNCTION mcp_area(route_id text, identity_key text) RETURNS text
LANGUAGE sql STABLE AS $$
 SELECT coalesce(
  (SELECT area FROM mcp_area_choices WHERE route=route_id AND principal=identity_key),
  (SELECT min(area) FROM (
   SELECT DISTINCT 'alert/'||subject AS signal, area FROM notification_areas
   WHERE connector=split_part(route_id,'.',1) AND account=identity_key
   UNION
   SELECT 'topic/'||t.id::text,t.context_area FROM active_context_links l
   JOIN topics t ON t.id=l.topic_id WHERE l.connector=split_part(route_id,'.',1)
    AND l.account=identity_key AND t.context_state='confirmed' AND t.context_area<>''
  ) evidence HAVING count(DISTINCT signal)>=2 AND count(DISTINCT area)=1
    AND (SELECT learn FROM attention_settings)), '')
$$;
GRANT EXECUTE ON FUNCTION mcp_area(text,text) TO assistant_chat;
