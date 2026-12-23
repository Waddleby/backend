SET LOCAL search_path=assistant,public;

-- The gateway knows where an event can be opened and whom it was meant for.
-- Keep both for the brief after the event text itself is cleared.
ALTER TABLE connector_events
 ADD COLUMN link text NOT NULL DEFAULT '' CHECK(octet_length(link)<=320),
 ADD COLUMN audience text NOT NULL DEFAULT '' CHECK(audience IN ('','direct','thread','others'));

-- Waiting entries were saved with the internal account route in front.
UPDATE brief_items SET body=regexp_replace(body,'^[a-z]+_[0-9a-f]{16} · ','')
 WHERE kind='event' AND body ~ '^[a-z]+_[0-9a-f]{16} · ';
