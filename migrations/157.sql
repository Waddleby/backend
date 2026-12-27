SET LOCAL search_path=assistant,public;

-- One GitHub sign-in often covers several areas. A repository or an owner,
-- written as owner/*, can have its own. An empty area keeps it out of every
-- area.
CREATE TABLE repository_areas (
 route text NOT NULL, principal text NOT NULL,
 repository text NOT NULL CHECK (repository=lower(repository) AND char_length(repository) BETWEEN 3 AND 140),
 area text NOT NULL CHECK (char_length(area)<=48),
 PRIMARY KEY(route,principal,repository)
);
GRANT SELECT,INSERT,DELETE ON repository_areas TO assistant_chat;
