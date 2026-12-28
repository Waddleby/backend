SET LOCAL search_path=assistant,public;

-- Research, private work and tasks can send the browsing agent to a page as well.
-- The report then goes to whoever asked and not into the conversation.
ALTER TABLE browser_runs ALTER COLUMN message_id DROP NOT NULL,
 ADD COLUMN asker text NOT NULL DEFAULT '' CHECK(asker IN ('','research','worker','task')),
 -- The research turn, the private job or the task.
 ADD COLUMN asker_id uuid,
 -- Research waits for its report. Without a recent sign of it the job stops.
 ADD COLUMN wanted_at timestamptz,
 ADD CHECK((asker='')=(asker_id IS NULL)),
 ADD CHECK(message_id IS NOT NULL OR asker IN ('research','worker'));
CREATE INDEX browser_askers ON browser_runs(asker_id) WHERE asker<>'';
