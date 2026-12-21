SET LOCAL search_path=assistant,public;

-- Source links remain local. They carry no raw provider content.
CREATE TABLE booking_reviews (
 request_id uuid PRIMARY KEY REFERENCES chat_requests,
 account text NOT NULL,
 reference text NOT NULL,
 generation bigint NOT NULL,
 FOREIGN KEY(account,reference) REFERENCES booking_findings,
 UNIQUE(account,reference,generation)
);
GRANT SELECT,INSERT ON booking_reviews TO assistant_chat;
CREATE VIEW booking_status AS
 SELECT v.request_id, f.reference, f.members, v.account, v.generation, 'create_email'=ANY(a.operations) AS can_send,
 CASE WHEN f.state<>'conflict' OR f.mode<>'active' OR f.generation<>v.generation OR a.account<>v.account THEN 'changed'
 WHEN EXISTS(SELECT FROM notification_preferences n WHERE n.connector='google' AND n.account=v.account AND n.choice='mute'
   AND (n.subject='from:'||(r.proposal->>'destination') OR EXISTS(SELECT FROM jsonb_array_elements(f.members) x WHERE x->>'resource'=n.subject))) THEN 'muted'
 WHEN a.seen_at<=now()-interval '60 seconds' OR a.read_at<=now()-interval '5 minutes' OR a.read_at IS NULL
   OR (a.gap_at>a.read_at AND a.last_gap='read_failed') THEN 'unverified'
 ELSE '' END AS reason
 FROM booking_reviews v JOIN booking_findings f USING(account,reference) JOIN chat_requests r ON r.id=v.request_id
 JOIN connector_accounts a ON a.id='google';
GRANT SELECT ON booking_status TO assistant_chat;

-- Independent of notification policy and inference attempts. Entries carry no
-- messages, user names, device tokens or evidence text.
CREATE TABLE notice_decisions(
 source_id uuid PRIMARY KEY,
 kind text NOT NULL,
 outcome text NOT NULL,
 reason text NOT NULL,
 message_id uuid,
 decided_at timestamptz NOT NULL DEFAULT now(),
 released_at timestamptz
);
CREATE INDEX notice_decided ON notice_decisions(decided_at);
CREATE TABLE push_attempts(
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 notice_id uuid NOT NULL,
 started_at timestamptz NOT NULL DEFAULT now(),
 outcome text NOT NULL DEFAULT 'unknown'
);
CREATE INDEX push_attempt_time ON push_attempts(started_at);
GRANT SELECT,INSERT,UPDATE,DELETE ON notice_decisions,push_attempts TO assistant_chat;
