SET LOCAL search_path=assistant,public;

ALTER TABLE attention_settings
 ADD COLUMN learn boolean NOT NULL DEFAULT false,
 ADD COLUMN lead_minutes integer NOT NULL DEFAULT 15 CHECK(lead_minutes BETWEEN 1 AND 120),
 ADD COLUMN lead_fixed boolean NOT NULL DEFAULT false;
ALTER TABLE brief_plans ADD COLUMN anchor text NOT NULL DEFAULT '' CHECK(anchor IN ('','start','end'));
-- One current change per preference. A correction replaces the identifier,
-- so an old Undo can never overwrite a newer decision.
CREATE TABLE adaptations (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 kind text NOT NULL CHECK(kind IN ('hours','meeting','priority')),
 connector text NOT NULL DEFAULT '',
 principal text NOT NULL DEFAULT '',
 subject text NOT NULL DEFAULT '',
 positive boolean NOT NULL DEFAULT true,
 pinned boolean NOT NULL DEFAULT false,
 previous jsonb NOT NULL DEFAULT '{}',
 explanation text NOT NULL DEFAULT '',
 changed_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(kind,connector,principal,subject)
);
GRANT SELECT,INSERT,UPDATE,DELETE ON adaptations TO assistant_chat;
