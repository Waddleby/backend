SET LOCAL search_path = assistant, public;

-- A booking identifies one occurrence in one conversation. Adapters give
-- each source its own increasing revision and supply venue-local dates.
CREATE TABLE chat_booking_dates (
    topic_id uuid NOT NULL REFERENCES topics,
    booking_key text NOT NULL,
    label text NOT NULL,
    confirmed text NOT NULL DEFAULT '',
    calendar text NOT NULL DEFAULT '',
    recipient text NOT NULL DEFAULT '',
    confirmation_rev bigint NOT NULL DEFAULT 0,
    calendar_rev bigint NOT NULL DEFAULT 0,
    draft_id uuid REFERENCES chat_requests,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (topic_id,booking_key)
);
GRANT SELECT,INSERT,UPDATE ON chat_booking_dates TO assistant_chat;

-- The original evidence and proposal are immutable. Client edits can
-- replace only a local draft's subject and body.
ALTER TABLE chat_requests
    ADD COLUMN draft_rev bigint NOT NULL DEFAULT 0,
    ADD COLUMN draft_subject text,
    ADD COLUMN draft_body text,
    ADD CONSTRAINT only_local_draft_edits CHECK (
        (draft_rev=0 AND draft_subject IS NULL AND draft_body IS NULL)
        OR (proposal->>'tool' IS NOT DISTINCT FROM 'booking_draft' AND draft_rev>0)
    );
GRANT UPDATE(draft_rev,draft_subject,draft_body) ON chat_requests TO assistant_chat;
