-- Expanded discovery is opt-in v5 authority; existing rows are never rewritten.
-- Saved templates and approved groups retain their original size bounds.
-- Before rolling back, stop automatic management and drain the native runner.
ALTER TABLE groups DROP CONSTRAINT IF EXISTS groups_procurement_management_contract;
ALTER TABLE groups ADD CONSTRAINT groups_procurement_management_contract
CHECK (procurement_management IS NULL OR ((
 jsonb_typeof(procurement_management)='object'
 AND jsonb_typeof(procurement_management->'revision')='number'
 AND CASE WHEN procurement_management->>'revision' ~ '^[1-9][0-9]{0,15}$'
   THEN (procurement_management->>'revision')::numeric<=9007199254740991 ELSE false END
 AND jsonb_typeof(procurement_management->'version')='number'
 AND ((procurement_management->>'version'='1'
   AND procurement_management-ARRAY['version','revision','mode']::text[]='{}'::jsonb
   AND procurement_management->>'mode' IN ('manual','review'))
 OR (procurement_management->>'version' IN ('2','3','4','5')
   AND CASE procurement_management->>'version'
     WHEN '2' THEN procurement_management->>'mode'='review' AND procurement_management-ARRAY['version','revision','mode','scopes']::text[]='{}'::jsonb
     WHEN '3' THEN procurement_management->>'mode'='auto' AND procurement_management-ARRAY['version','revision','mode','scopes','last_run']::text[]='{}'::jsonb
     ELSE procurement_management->>'mode'='auto'
       AND procurement_management-ARRAY['version','revision','mode','scopes','last_run','approved_source_group_ids']::text[]='{}'::jsonb
       AND CASE WHEN jsonb_typeof(procurement_management->'approved_source_group_ids')='array'
         THEN jsonb_array_length(procurement_management->'approved_source_group_ids') BETWEEN 1 AND 100 ELSE false END END
   AND CASE WHEN jsonb_typeof(procurement_management->'scopes')='array'
     THEN jsonb_array_length(procurement_management->'scopes') BETWEEN 1 AND 100 ELSE false END))
) IS TRUE));
