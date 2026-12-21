SET LOCAL search_path=assistant,public;

-- Older installations have no provenance for an unchanged default clock.
ALTER TABLE attention_settings ADD COLUMN hours_set boolean NOT NULL DEFAULT false;
UPDATE attention_settings SET hours_set=true
 WHERE days <> ARRAY['mon','tue','wed','thu','fri'] OR starts <> '09:00' OR ends <> '17:00';

-- A correction affects delivery timing only, never project or memory scope.
CREATE TABLE notification_areas (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 connector text NOT NULL,
 account text NOT NULL,
 subject text NOT NULL CHECK (subject<>''),
 area text NOT NULL CHECK (char_length(area) BETWEEN 1 AND 48),
 UNIQUE(connector,account,subject)
);
GRANT SELECT,INSERT,UPDATE(area),DELETE ON notification_areas TO assistant_chat;

CREATE VIEW matched_notification_areas AS
 SELECT e.id, a.area FROM connector_events e
 JOIN wake_preferences p ON p.id=e.id
 JOIN notification_areas a ON a.connector=e.connector AND a.account=e.account AND a.subject=p.subject;
GRANT SELECT ON matched_notification_areas TO assistant_chat;

-- Resolve timing consistently when publishing, draining briefs and pushing.
CREATE FUNCTION notice_delivery_area(event_id uuid, topic uuid, fallback text)
RETURNS text LANGUAGE sql STABLE AS $$
 SELECT coalesce((SELECT area FROM matched_notification_areas WHERE id=event_id),
                 nullif(topic_area(topic),''),fallback)
$$;
GRANT EXECUTE ON FUNCTION notice_delivery_area(uuid,uuid,text) TO assistant_chat;
