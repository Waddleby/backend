SET LOCAL search_path=assistant,public;
-- reply_to pairs a provider result with its input. Owner quotes are separate
-- so replying never consumes the original turn's one assistant response.
CREATE TABLE chat_quotes (
 message_id uuid PRIMARY KEY REFERENCES chat_entries(message_id) ON DELETE CASCADE,
 quoted_id uuid NOT NULL REFERENCES chat_entries(message_id),
 correction_for uuid REFERENCES chat_requests(id),
 CHECK(message_id<>quoted_id)
);
CREATE INDEX chat_quote_corrections ON chat_quotes(correction_for) WHERE correction_for IS NOT NULL;
GRANT SELECT,INSERT ON chat_quotes TO assistant_chat;
