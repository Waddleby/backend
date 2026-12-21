SET LOCAL search_path = assistant, public;
-- Retain the explanation with the decision, not the provider's original body.
ALTER TABLE connector_events ADD COLUMN explanation text NOT NULL DEFAULT '',
 ADD COLUMN suggestion text NOT NULL DEFAULT '';
GRANT UPDATE(explanation,suggestion) ON connector_events TO assistant_chat;
CREATE INDEX feedback_window ON connector_events(connector,account,resource_id,received_at DESC);
ALTER TABLE chat_automation ADD COLUMN last_evening date;
GRANT UPDATE(last_evening) ON chat_automation TO assistant_chat;
CREATE TABLE chat_briefs (
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 period text NOT NULL CHECK(period IN ('morning','evening'))
);
GRANT SELECT, INSERT ON chat_briefs TO assistant_chat;
