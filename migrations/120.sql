SET LOCAL search_path=assistant,public;

-- The owner's standing instruction is separate from the model-editable goal.
ALTER TABLE topics ADD COLUMN managed_goal text NOT NULL DEFAULT '',
 ADD COLUMN milestones_planned boolean NOT NULL DEFAULT false;
GRANT UPDATE(managed_goal,milestones_planned) ON topics TO assistant_chat;

