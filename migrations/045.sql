SET LOCAL search_path = assistant, public;
-- The on-demand report reads by intake time, independent of the live queue.
CREATE INDEX connector_intake ON connector_events(received_at);
