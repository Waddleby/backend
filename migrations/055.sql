SET LOCAL search_path=assistant,public;

-- Choice state belongs to the owner. Refreshing the evidence never changes it.
CREATE TABLE shortlists (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 topic_id uuid NOT NULL REFERENCES topics,
 title text NOT NULL, category text NOT NULL, basis text NOT NULL,
 rev bigint NOT NULL DEFAULT 1,
 observed_at timestamptz NOT NULL,
 message_id uuid NOT NULL REFERENCES messages
);
CREATE UNIQUE INDEX shortlist_title ON shortlists(topic_id,lower(title),category,basis);
CREATE TABLE shortlist_options (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 list_id uuid NOT NULL REFERENCES shortlists,
 label text NOT NULL,
 state text NOT NULL DEFAULT 'open' CHECK(state IN ('open','selected','dismissed'))
);
CREATE UNIQUE INDEX option_label ON shortlist_options(list_id,lower(label));
CREATE UNIQUE INDEX one_selected ON shortlist_options(list_id) WHERE state='selected';
CREATE TABLE option_reports (
 option_id uuid NOT NULL REFERENCES shortlist_options,
 message_id uuid NOT NULL REFERENCES messages,
 observed_at timestamptz NOT NULL,
 evidence jsonb NOT NULL,
 PRIMARY KEY(option_id,message_id)
);
CREATE INDEX recent_quotes ON option_reports(option_id,observed_at DESC);
GRANT SELECT,INSERT,UPDATE(message_id,observed_at,rev) ON shortlists TO assistant_chat;
GRANT SELECT,INSERT,UPDATE(state) ON shortlist_options TO assistant_chat;
GRANT SELECT,INSERT ON option_reports TO assistant_chat;
-- A held comparison becomes visible only alongside its own result.
ALTER TABLE chat_schedule_runs ADD COLUMN comparisons jsonb;
GRANT UPDATE(comparisons) ON chat_schedule_runs TO assistant_chat;
