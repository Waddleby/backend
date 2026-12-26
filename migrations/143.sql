SET LOCAL search_path=assistant,public;

-- When Pip may ask about a sign-in the owner did not mention. Showing the
-- question at once is the default. Push still follows quiet hours.
ALTER TABLE attention_settings ADD COLUMN sign_in text NOT NULL DEFAULT 'now' CHECK(sign_in IN ('now','morning','off'));
