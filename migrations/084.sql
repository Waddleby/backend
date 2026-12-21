SET LOCAL search_path = assistant, public;
-- Each named project has its own comparison receipts.
ALTER TABLE topic_consults DROP CONSTRAINT topic_consults_pkey, ADD PRIMARY KEY (attempt,topic_id);
