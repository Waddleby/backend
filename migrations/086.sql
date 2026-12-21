SET LOCAL search_path=assistant,public;

-- Feedback is an owner observation about this choice, not a global rule.
-- Its own revision keeps feedback edits independent of the budget Undo chain.
ALTER TABLE shortlist_options
 ADD COLUMN feedback_rev bigint NOT NULL DEFAULT 1,
 ADD COLUMN outcome text NOT NULL DEFAULT '' CHECK(outcome IN ('','reason','worked','regret')),
 ADD COLUMN reason text NOT NULL DEFAULT '' CHECK(char_length(reason)<=400),
 ADD COLUMN feedback_at timestamptz,
 ADD COLUMN feedback_seq bigint;
GRANT UPDATE(feedback_rev,outcome,reason,feedback_at,feedback_seq) ON shortlist_options TO assistant_chat;

CREATE FUNCTION clear_choice_feedback() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 NEW.feedback_rev := OLD.feedback_rev + 1;
 NEW.outcome := '';
 NEW.reason := '';
 NEW.feedback_at := NULL;
 NEW.feedback_seq := NULL;
 RETURN NEW;
END
$$;
CREATE TRIGGER choice_state_changed BEFORE UPDATE OF state ON shortlist_options
 FOR EACH ROW WHEN (OLD.state IS DISTINCT FROM NEW.state) EXECUTE FUNCTION clear_choice_feedback();

ALTER VIEW owner_evidence RENAME TO evidence_before_choices;
CREATE VIEW owner_evidence AS
SELECT * FROM evidence_before_choices
UNION ALL
SELECT 'decisions','feedback/'||o.id,l.topic_id,l.message_id,o.feedback_at,o.outcome,
       l.title||' · '||o.label,concat_ws(' · ',o.state,o.outcome,o.reason),o.feedback_seq,
       sha256(convert_to(jsonb_build_array(l.topic_id,l.message_id,o.id,o.feedback_rev)::text,'UTF8'))
FROM shortlist_options o JOIN shortlists l ON l.id=o.list_id
JOIN topics t ON t.id=l.topic_id JOIN messages m ON m.id=l.message_id
JOIN chat_entries e ON e.message_id=l.message_id
WHERE o.outcome<>'' AND o.state<>'open' AND t.in_workspace AND t.codex_visible AND t.state='active'
 AND m.erased_at IS NULL AND NOT e.private_input AND NOT e.memory_command AND m.call_id IS NULL
 AND o.feedback_seq>coalesce((SELECT max(context_floor) FROM chat_memory b JOIN topics x ON x.id=b.chat_id
 WHERE x.is_chat OR b.chat_id=l.topic_id),0);
GRANT SELECT ON owner_evidence TO assistant_chat;
