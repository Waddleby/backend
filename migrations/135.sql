SET LOCAL search_path=assistant,public;

-- Admission refusals do not consume the assessment failure allowance.
ALTER TABLE connector_events ADD COLUMN busy_delay integer NOT NULL DEFAULT 0
 CHECK (busy_delay BETWEEN 0 AND 30);
GRANT UPDATE(busy_delay) ON connector_events TO assistant_chat;
