SET LOCAL search_path=assistant,public;

-- Keep the periodic sweep independent of the number of completed model calls.
CREATE INDEX discarded_admissions ON inference_attempts(finished_at)
 WHERE outcome='busy' AND disposition='discarded';
