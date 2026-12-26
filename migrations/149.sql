SET LOCAL search_path=assistant,public;

-- Requests can now come from Slack, GitHub and Linear too.
ALTER TABLE open_requests ADD COLUMN route text NOT NULL DEFAULT '', ADD COLUMN review boolean NOT NULL DEFAULT false;
DELETE FROM open_requests;
DELETE FROM request_scans;

-- Where the owner asked something in Slack. Only IDs, no text. The gateway
-- reads that one place again once an answer is late.
CREATE TABLE request_leads (
 account text NOT NULL,
 channel text NOT NULL CHECK(char_length(channel)<=40),
 message text NOT NULL CHECK(char_length(message)<=40),
 thread text NOT NULL DEFAULT '' CHECK(char_length(thread)<=40),
 asked_at timestamptz NOT NULL,
 PRIMARY KEY(account,channel,message)
);
GRANT SELECT,INSERT,DELETE ON request_leads TO assistant_chat;
