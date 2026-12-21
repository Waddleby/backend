SET LOCAL search_path=assistant,public;

ALTER TABLE chat_automation
 ADD COLUMN assistant_name text NOT NULL DEFAULT '' CHECK (char_length(assistant_name)<=48),
 ADD COLUMN assistant_color text NOT NULL DEFAULT 'Lake' CHECK (assistant_color IN ('Lake','Moss','Ember')),
 ADD COLUMN identity_rev bigint NOT NULL DEFAULT 0 CHECK (identity_rev>=0);
GRANT UPDATE(assistant_name,assistant_color,identity_rev) ON chat_automation TO assistant_chat;
