-- Turns of the last 7 days by job. Counts and sizes only.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '15s';
SELECT coalesce(metrics->>'role','unknown') AS role, kind, coalesce(metrics->>'work','') AS work,
 metrics->>'model' AS model, metrics->>'effort' AS effort, count(*) AS turns,
 count(*) FILTER (WHERE outcome IN ('failed','unknown')) AS failed,
 count(*) FILTER (WHERE disposition='discarded') AS discarded,
 round((percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM finished_at-started_at)))::numeric,1) AS median_s,
 round((percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM finished_at-started_at)))::numeric,1) AS p95_s,
 sum((metrics->>'input')::bigint) AS input, sum((metrics->>'cached')::bigint) AS cached, sum((metrics->>'output')::bigint) AS output
FROM inference_attempts WHERE started_at>now()-interval '7 days' AND outcome<>'busy'
GROUP BY 1,2,3,4,5 ORDER BY sum((metrics->>'input')::bigint) DESC NULLS LAST;
ROLLBACK;
