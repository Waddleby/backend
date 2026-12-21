SET LOCAL search_path = assistant, public;
ALTER TABLE connector_writes
 ADD COLUMN before_state text,
 ADD COLUMN observation text,
 ADD COLUMN receipt_reason text,
 ADD COLUMN retried boolean NOT NULL DEFAULT false;
GRANT UPDATE(observation,receipt_reason,retried) ON connector_writes TO assistant_chat;
