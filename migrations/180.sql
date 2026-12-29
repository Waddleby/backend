SET LOCAL search_path=assistant,public;

-- When the owner was last in front of an app. While one is in front, the time
-- is a little ahead and is renewed. Apps that never say so leave it alone.
CREATE TABLE owner_seen (
 one boolean PRIMARY KEY DEFAULT true CHECK(one),
 until timestamptz NOT NULL DEFAULT '-infinity'
);
INSERT INTO owner_seen DEFAULT VALUES;
GRANT SELECT,UPDATE(until) ON owner_seen TO assistant_chat;

-- An answer that arrived after the owner left the app.
ALTER TABLE chat_push DROP CONSTRAINT chat_push_kind_check,
 ADD CONSTRAINT chat_push_kind_check CHECK(kind IN ('brief','urgent','update','reply'));
