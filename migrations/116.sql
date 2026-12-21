SET LOCAL search_path=assistant,public;

-- A signal arriving during a check must survive completion of that check.
ALTER TABLE mcp_polls ADD COLUMN webhook_due boolean NOT NULL DEFAULT false;
CREATE TABLE webhook_receipts (
 route text NOT NULL,
 digest text NOT NULL,
 received_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(route,digest)
);
CREATE INDEX webhook_receipts_age ON webhook_receipts(received_at);
GRANT SELECT,INSERT,DELETE ON webhook_receipts TO assistant_chat;
