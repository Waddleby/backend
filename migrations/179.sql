SET LOCAL search_path=assistant,public;

-- When a job was told something, such as that the owner used its page by hand.
ALTER TABLE browser_notes ADD COLUMN at timestamptz NOT NULL DEFAULT now();
