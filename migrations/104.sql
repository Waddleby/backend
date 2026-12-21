SET LOCAL search_path=assistant,public;

-- The link lives on the revocable notebook entry, never a copy of its text
-- in chat. Historical counts alone cannot identify an earlier note reliably.
ALTER TABLE memory_records ADD COLUMN saved_by uuid REFERENCES messages(id) ON DELETE SET NULL;
