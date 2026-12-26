SET LOCAL search_path=assistant,public;

-- What happens to login codes in mail: hidden, sent to the owner, or readable
-- like any other text. Only the owner changes it, in Settings.
ALTER TABLE attention_settings ADD COLUMN login_codes text NOT NULL DEFAULT 'hide' CHECK(login_codes IN ('hide','notify','show'));

-- A code beside the message that announced it. The message never has the code,
-- so no prompt can. It stays out of the write-ahead log and is cleared by a
-- database crash.
CREATE UNLOGGED TABLE login_codes (
 message_id uuid PRIMARY KEY REFERENCES messages ON DELETE CASCADE,
 code text NOT NULL CHECK(octet_length(code)<=24),
 expires_at timestamptz NOT NULL DEFAULT now()+interval '10 minutes'
);
GRANT SELECT,INSERT,DELETE ON login_codes TO assistant_chat;
