SET LOCAL search_path=assistant,public;

-- A form of a website that the owner fills in and confirms. Only its labels and
-- what Pip had already chosen are kept. What the owner enters is never stored.
ALTER TABLE browser_runs ADD COLUMN form jsonb,
 DROP CONSTRAINT browser_runs_waits_for_check,
 -- While sending, nobody else may use the same confirmation.
 ADD CONSTRAINT browser_runs_waits_for_check CHECK(waits_for IN ('','answer','window','form','sending')),
 ADD CHECK((form IS NOT NULL)=(waits_for IN ('form','sending')));
