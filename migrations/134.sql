SET LOCAL search_path=assistant,public;

-- Keep group membership after erasing an expired receipt's private payload.
-- Legacy receipts have no reliable membership and cannot authorize a continuation.
ALTER TABLE gateway_receipts ADD COLUMN origin uuid;
CREATE INDEX gateway_receipts_group ON gateway_receipts(origin,expires) WHERE origin IS NOT NULL;
