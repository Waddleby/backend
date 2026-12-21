SET LOCAL search_path=assistant,public;

-- Move a queued review ahead of its peers without changing the promised
-- return time, wake eligibility or lease of any running work.
ALTER TABLE agent_jobs ADD COLUMN prioritized boolean NOT NULL DEFAULT false;

ALTER TABLE memory_records DROP CONSTRAINT memory_records_category_check,
 ADD CHECK(category IN ('general','travel','lodging','home','work','agenda','delivery','project','decisions','communication','routines','avoidance','research','example_prefer','example_avoid'));

-- Retain only the preceding project window. A memory reset invalidates it.
ALTER TABLE topics ADD COLUMN previous_window daterange, ADD COLUMN window_seq bigint;
GRANT UPDATE(previous_window,window_seq) ON topics TO assistant_chat;
