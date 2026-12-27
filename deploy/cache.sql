-- Prompt cache reuse of the last 7 days by role. Counts and sizes only.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '15s';
\echo Reuse by role. "first" is the first request of a turn, so only reuse between turns.
WITH runs AS (
 SELECT coalesce(metrics->>'role','unknown') AS role, kind, started_at,
  (metrics->>'input')::bigint AS input, coalesce((metrics->>'cached')::bigint,0) AS cached,
  (metrics#>>'{cache,firstInput}')::bigint AS first_input, coalesce((metrics#>>'{cache,firstCached}')::bigint,0) AS first_cached,
  metrics#>>'{cache,prefix}' AS prefix,
  started_at-lag(started_at) OVER (PARTITION BY metrics->>'role' ORDER BY started_at) AS gap
 FROM inference_attempts WHERE started_at>now()-interval '7 days' AND outcome<>'busy' AND metrics ? 'input'
)
SELECT role, kind, count(*) AS turns, sum(input) AS input, round(100.0*sum(cached)/nullif(sum(input),0)) AS cached_pct,
 round(100.0*sum(first_cached)/nullif(sum(first_input),0)) AS first_pct, count(DISTINCT prefix) AS prefixes,
 date_trunc('second',percentile_cont(0.5) WITHIN GROUP (ORDER BY gap)) AS median_gap
FROM runs GROUP BY role, kind ORDER BY sum(input) DESC;
\echo Hits by time since the previous turn with the same prefix.
WITH runs AS (
 SELECT coalesce((metrics#>>'{cache,firstCached}')::bigint,0)>0 AS hit,
  started_at-lag(started_at) OVER (PARTITION BY metrics#>>'{cache,prefix}' ORDER BY started_at) AS gap
 FROM inference_attempts WHERE started_at>now()-interval '7 days' AND outcome<>'busy' AND metrics#>'{cache,prefix}' IS NOT NULL
)
SELECT CASE WHEN gap<interval '5 minutes' THEN '1. under 5 min' WHEN gap<interval '15 minutes' THEN '2. 5 to 15 min'
 WHEN gap<interval '30 minutes' THEN '3. 15 to 30 min' ELSE '4. longer' END AS since_previous,
 count(*) AS turns, count(*) FILTER (WHERE hit) AS hits
FROM runs WHERE gap IS NOT NULL GROUP BY 1 ORDER BY 1;
ROLLBACK;
