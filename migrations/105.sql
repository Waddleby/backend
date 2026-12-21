SET LOCAL search_path=assistant,public;

-- The assistant's role belongs to its global identity. Like other profile
-- text it is individually reviewable, editable and forgettable.
ALTER TABLE memory_records DROP CONSTRAINT memory_records_category_check,
 ADD CHECK(category IN ('general','travel','lodging','home','work','agenda','delivery','project','decisions','communication','routines','avoidance','research','example_prefer','example_avoid','about','core','conventions','identity'));
-- A setup request is isolated from other input even on retry. This opaque
-- revision remains a marker if the owner withdraws the original role.
ALTER TABLE chat_entries ADD COLUMN setup_role uuid;
GRANT UPDATE(setup_role) ON chat_entries TO assistant_chat;
