SET LOCAL search_path=assistant,public;
CREATE TABLE chat_panels(
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 panel jsonb NOT NULL CHECK(jsonb_typeof(panel)='object')
);
GRANT SELECT,INSERT ON chat_panels TO assistant_chat;
