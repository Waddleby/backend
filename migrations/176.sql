SET LOCAL search_path=assistant,public;

-- An open approval no longer holds back the decided ones of its group, so one
-- owner message can have several follow-ups. reviews names what each of them
-- reported. Rows from before reported their whole group and keep an empty list.
ALTER TABLE review_returns DROP CONSTRAINT review_returns_pkey, DROP CONSTRAINT review_returns_message_id_key,
 ADD PRIMARY KEY(message_id), ADD COLUMN reviews uuid[] NOT NULL DEFAULT '{}';
CREATE INDEX review_returns_group ON review_returns(origin);
