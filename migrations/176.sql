SET LOCAL search_path=assistant,public;

-- An open approval no longer holds back the decided ones of its group, so one
-- owner message can have several follow-ups. reviews names what each of them
-- reported. Rows from before reported their whole group and keep an empty list.
ALTER TABLE review_returns DROP CONSTRAINT review_returns_pkey, DROP CONSTRAINT review_returns_message_id_key,
 ADD PRIMARY KEY(message_id), ADD COLUMN reviews uuid[] NOT NULL DEFAULT '{}';
CREATE INDEX review_returns_group ON review_returns(origin);

-- A restored backup holds requests that were decided after it was made. Each
-- one remembers the database it was written in. A dump that is restored gets
-- another table, database or cluster. A recovery to an earlier point in time,
-- or a replica that takes over, starts another timeline. Either way the open
-- requests are recognized and ended. Requests that are open during this upgrade
-- belong to this database.
CREATE FUNCTION receipt_place() RETURNS text LANGUAGE sql STABLE AS $$
 SELECT (SELECT system_identifier::text FROM pg_catalog.pg_control_system())
  ||'/'||(SELECT oid FROM pg_catalog.pg_database WHERE datname=pg_catalog.current_database())
  ||'/'||pg_catalog.to_regclass('assistant.gateway_receipts')::oid
  ||'/'||left(pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_lsn()),8)
$$;
ALTER TABLE gateway_receipts ADD COLUMN place text NOT NULL DEFAULT receipt_place();
