SET LOCAL search_path=assistant,public;

-- A review stores no second copy of project facts. A digest prevents an
-- unchanged issue from spending another check or undoing a dismissal.
ALTER TABLE chat_schedules ADD COLUMN project_review boolean NOT NULL DEFAULT false;
GRANT INSERT(project_review) ON chat_schedules TO assistant_chat;
CREATE TABLE project_reviews (
 topic_id uuid PRIMARY KEY REFERENCES topics,
 rev bigint NOT NULL DEFAULT 1,
 basis text NOT NULL,
 assessment text NOT NULL,
 initiative text NOT NULL,
 checked_at timestamptz NOT NULL,
 next_at timestamptz NOT NULL,
 show_at timestamptz NOT NULL,
 dismissed boolean NOT NULL DEFAULT false,
 schedule_id uuid UNIQUE REFERENCES chat_schedules
);
CREATE INDEX review_due ON project_reviews(next_at);
GRANT SELECT,INSERT,UPDATE ON project_reviews TO assistant_chat;
