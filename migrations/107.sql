SET LOCAL search_path=assistant,public;

-- The owner label helps choose an account. It is never an approval principal.
ALTER TABLE connector_accounts ADD COLUMN display_label text NOT NULL DEFAULT ''
    CHECK (char_length(display_label) <= 64);
