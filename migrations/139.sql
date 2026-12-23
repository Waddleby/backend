SET LOCAL search_path=assistant,public;

-- Several accounts of one provider can share a label. The address tells the
-- owner which is which. It is display data, never an identity or a grant.
ALTER TABLE connector_accounts ADD COLUMN address text NOT NULL DEFAULT '' CHECK(octet_length(address)<=320);
