SET LOCAL search_path = assistant, public;
CREATE TABLE notification_preferences (
 connector text NOT NULL, account text NOT NULL, subject text NOT NULL,
 event_id uuid NOT NULL REFERENCES connector_events, choice text NOT NULL CHECK(choice IN ('helpful','quiet','mute','repeat')),
 PRIMARY KEY(connector,account,subject)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON notification_preferences TO assistant_chat;
CREATE VIEW wake_preferences AS
SELECT e.id, coalesce('watch:'||e.watch_id::text,e.resource_id) AS subject,
 coalesce(p.choice,'') AS choice
FROM connector_events e LEFT JOIN notification_preferences p ON p.connector=e.connector AND p.account=e.account
 AND p.subject=coalesce('watch:'||e.watch_id::text,e.resource_id);
GRANT SELECT ON wake_preferences TO assistant_chat;
