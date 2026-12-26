SET LOCAL search_path=assistant,public;

-- Remember the calendar entry behind a day's classification. While that entry
-- is still there, another change in the calendar cannot end a vacation.
ALTER TABLE day_context ADD COLUMN support text NOT NULL DEFAULT '';

-- A late renewal of today's estimate is not a return to work.
CREATE OR REPLACE FUNCTION day_mode(local_at timestamp) RETURNS text LANGUAGE sql STABLE AS $$
 SELECT coalesce(d.owner_mode,
   CASE WHEN d.inferred IN ('vacation','off') OR d.valid_until>now() AND d.inferred<>'ordinary' THEN d.inferred END,
   CASE WHEN EXISTS (
       SELECT FROM mcp_polls p JOIN connector_accounts c ON c.id=p.connector AND c.account=p.principal
       CROSS JOIN LATERAL jsonb_array_elements(c.resources) r
       WHERE p.route=c.id AND c.id ~ '^holidays_[0-9a-f]{16}$' AND p.last_success IS NOT NULL AND p.failures=0
       AND p.next_check>now()-interval '2 minutes' AND starts_with(r->>'id','holidays:dayoff:'||local_at::date::text||':')
       AND NOT EXISTS(SELECT FROM notification_preferences n WHERE n.connector=c.id AND n.account=c.account AND n.subject=r->>'id' AND n.choice='mute')
   ) THEN 'off' END,
   CASE WHEN a.hours_set AND NOT ((ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM local_at)::int]=ANY(a.days)) THEN 'off'
        WHEN NOT a.hours_set AND extract(isodow FROM local_at)>5 THEN 'weekend'
        WHEN EXISTS (SELECT FROM day_context prev WHERE prev.day BETWEEN local_at::date-4 AND local_at::date-1
           AND coalesce(prev.owner_mode,prev.inferred)='vacation'
           AND NOT EXISTS (SELECT FROM generate_series(1,local_at::date-prev.day-1) n
             WHERE (ARRAY['mon','tue','wed','thu','fri','sat','sun'])[extract(isodow FROM prev.day+n)::int]=ANY(a.days)
             AND NOT EXISTS(SELECT FROM day_context p WHERE p.day=prev.day+n AND coalesce(p.owner_mode,p.inferred) IN ('vacation','off'))))
           THEN 'returning'
        WHEN a.hours_set THEN 'work' ELSE 'ordinary' END)
 FROM attention_settings a LEFT JOIN day_context d ON d.day=local_at::date
$$;
