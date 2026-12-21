SET LOCAL search_path=assistant,public;

-- Bounded, read-only runs use the same clock, leases, budget and cancellation
-- as owner schedules. A slot belongs to one meeting occurrence or first run.
ALTER TABLE chat_schedules ADD COLUMN assistant_check jsonb,
    ADD CONSTRAINT assistant_check_once CHECK (assistant_check IS NULL OR
      (kind='followup' AND cadence='once' AND assistant_check ? 'slot'));
CREATE UNIQUE INDEX assistant_check_slot ON chat_schedules ((assistant_check->>'slot'))
    WHERE assistant_check IS NOT NULL;
