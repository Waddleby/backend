SET LOCAL search_path=assistant,public;

-- Recent articles from feeds the owner added, for a news section in a brief.
-- They create no events, so a busy feed never interrupts or starts a model.
CREATE TABLE feed_articles (
 account text NOT NULL,
 id text NOT NULL,
 feed text NOT NULL CHECK(char_length(feed)<=80),
 title text NOT NULL CHECK(char_length(title)<=240),
 link text NOT NULL CHECK(char_length(link)<=600),
 published timestamptz NOT NULL,
 seen_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(account,id)
);
CREATE INDEX feed_recent ON feed_articles(published DESC);
GRANT SELECT,INSERT,UPDATE,DELETE ON feed_articles TO assistant_chat;
