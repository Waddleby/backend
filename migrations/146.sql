SET LOCAL search_path=assistant,public;

-- What the owner asked other people for and nobody answered yet. The owner's
-- words stay only until a model has judged whether an answer is expected.
CREATE TABLE open_requests (
 account text NOT NULL,
 thread text NOT NULL,
 message text NOT NULL,
 recipient text NOT NULL CHECK(char_length(recipient)<=200),
 subject text NOT NULL CHECK(char_length(subject)<=200),
 words text NOT NULL DEFAULT '' CHECK(char_length(words)<=600),
 link text NOT NULL DEFAULT '' CHECK(char_length(link)<=400),
 sent_at timestamptz NOT NULL,
 verdict text NOT NULL DEFAULT '' CHECK(verdict IN ('','yes','no')),
 PRIMARY KEY(account,thread)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON open_requests TO assistant_chat;
CREATE TABLE request_scans (
 account text PRIMARY KEY,
 next_check timestamptz NOT NULL
);
GRANT SELECT,INSERT,UPDATE,DELETE ON request_scans TO assistant_chat;
