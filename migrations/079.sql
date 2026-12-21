SET LOCAL search_path=assistant,public;
ALTER TABLE project_reviews ADD COLUMN prepared_task uuid REFERENCES chat_tasks,
 ADD COLUMN preparation text NOT NULL DEFAULT '' CHECK(length(preparation)<=900);
