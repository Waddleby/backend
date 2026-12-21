SET LOCAL search_path=assistant,public;

-- Multiple readings can carry an unchanged deadline. Reusing the same
-- schedule preserves a cancellation, delivery or a deferred morning item.
CREATE TABLE record_followups (
 record_id uuid NOT NULL REFERENCES project_records,
 kind text NOT NULL CHECK(kind IN ('cancellation','payment','renewal','check_in','follow_up','alternative')),
 schedule_id uuid NOT NULL REFERENCES chat_schedules,
 cutoff timestamptz NOT NULL,
 PRIMARY KEY (record_id,kind)
);
CREATE INDEX record_followup_schedule ON record_followups(schedule_id);
GRANT SELECT,INSERT ON record_followups TO assistant_chat;
