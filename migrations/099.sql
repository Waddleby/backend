SET LOCAL search_path=assistant,public;

-- Owner-curated profile sections are versioned, revocable notebook records.
ALTER TABLE memory_records DROP CONSTRAINT memory_records_category_check,
 ADD CHECK(category IN ('general','travel','lodging','home','work','agenda','delivery','project','decisions','communication','routines','avoidance','research','example_prefer','example_avoid','about','core','conventions'));
