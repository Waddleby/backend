SET LOCAL search_path=assistant,public;

-- One card under a reply. A coding thread also keeps its address, so the card
-- can show its newest state. convertPanels fills this from chat_panels, which
-- stays for one release in case a card was converted wrongly.
CREATE TABLE chat_widgets(
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 connector text,
 thread text,
 CHECK((connector IS NULL)=(thread IS NULL))
);
GRANT SELECT,INSERT ON chat_widgets TO assistant_chat;
REVOKE INSERT ON chat_panels FROM assistant_chat;
