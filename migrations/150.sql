SET LOCAL search_path=assistant,public;

-- Quiet hours the owner chose in Settings or in chat. Without them the
-- server's configured hours apply. Equal ends turn quiet hours off.
ALTER TABLE attention_settings
 ADD COLUMN quiet_start text CHECK(quiet_start ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
 ADD COLUMN quiet_end text CHECK(quiet_end ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
 ADD CHECK((quiet_start IS NULL)=(quiet_end IS NULL));
