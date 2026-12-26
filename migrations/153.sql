SET LOCAL search_path=assistant,public;

-- How likely the owner wants to hear about an update before the next brief, as
-- judged with the decision, and what the learned threshold would have changed.
ALTER TABLE connector_events ADD COLUMN chance smallint CHECK(chance BETWEEN 0 AND 100),
 ADD COLUMN timing text NOT NULL DEFAULT '' CHECK(timing IN ('','hold','raise'));

-- A few updates Pip stayed quiet about and was unsure. The summary is there to
-- ask the owner once and is cleared with the answer or after a week.
CREATE TABLE quiet_samples(
 event_id uuid PRIMARY KEY REFERENCES connector_events ON DELETE CASCADE,
 connector text NOT NULL, account text NOT NULL, subject text NOT NULL,
 summary text NOT NULL CHECK(octet_length(summary)<=1024),
 chance smallint NOT NULL CHECK(chance BETWEEN 0 AND 100),
 created_at timestamptz NOT NULL DEFAULT now(),
 request_id uuid REFERENCES chat_requests ON DELETE SET NULL,
 position smallint,
 wanted boolean,
 answered_at timestamptz
);
CREATE INDEX quiet_samples_account ON quiet_samples(connector,account,answered_at);
GRANT UPDATE(chance,timing) ON connector_events TO assistant_chat;
GRANT SELECT,INSERT,UPDATE,DELETE ON quiet_samples TO assistant_chat;
