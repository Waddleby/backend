SET LOCAL search_path=assistant,public;

-- Not every owner has open source projects. Installations in use keep the
-- area and its timing rule. A new one starts with work and personal.
ALTER TABLE attention_settings ALTER COLUMN areas SET DEFAULT '{"work":{"mode":"work"},"personal":{"mode":"personal"}}';
UPDATE attention_settings SET areas=areas-'open_source' WHERE NOT EXISTS(SELECT FROM messages);
