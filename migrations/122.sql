SET LOCAL search_path=assistant,public;

-- A meeting is a reviewed, complete transcript. Ordinary files retain their
-- smaller preview limit. No audio or image payload belongs in this lane.
ALTER TABLE chat_files DROP CONSTRAINT chat_files_kind_check,
 ADD CONSTRAINT chat_files_kind_check CHECK(kind IN ('image','text','pdf','docx','meeting')),
 ADD CONSTRAINT meeting_text_only CHECK(kind<>'meeting' OR
  (original_size<=196608 AND NOT clipped AND preview_key IS NULL AND task_id IS NULL AND name LIKE '%.txt'));

