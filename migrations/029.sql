SET LOCAL search_path = assistant, public;
-- Gmail IDs identify a single email. Feedback applies to future messages
-- from that mailbox on this account. Keep the original ID for freshness.
ALTER TABLE connector_events ADD COLUMN mail_sender text;
CREATE INDEX sender_feedback ON connector_events(account,mail_sender,received_at DESC) WHERE mail_sender IS NOT NULL;
CREATE OR REPLACE VIEW wake_preferences AS
SELECT e.id,coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id) AS subject,
 coalesce(p.choice,'') AS choice
FROM connector_events e LEFT JOIN notification_preferences p ON p.connector=e.connector AND p.account=e.account
 AND p.subject=coalesce('watch:'||e.watch_id::text,'from:'||e.mail_sender,e.resource_id);
