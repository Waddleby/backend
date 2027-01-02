SET LOCAL search_path=assistant,public;

-- What the owner chose on the settings page for work in the background. Without a
-- row the variables from before the page count.
CREATE TABLE server_options (
 single boolean PRIMARY KEY DEFAULT true CHECK(single),
 rev bigint NOT NULL DEFAULT 1,
 options jsonb NOT NULL CHECK(jsonb_typeof(options)='object')
);
GRANT SELECT,INSERT,UPDATE(rev,options) ON server_options TO assistant_chat;
