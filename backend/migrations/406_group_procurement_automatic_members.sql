-- Explicit automatic authority reuses saved scopes and the original group.
-- Legacy NULL/v1/v2 rows and memberships are not rewritten. Before rollback,
-- stop auto using the current management API and drain the minute runner.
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
 OR (procurement_management->>'version' IN ('2','3')
   AND CASE WHEN procurement_management->>'version'='2'
     THEN procurement_management->>'mode'='review' AND procurement_management-ARRAY['version','revision','mode','scopes']::text[]='{}'::jsonb
     ELSE procurement_management->>'mode'='auto' AND procurement_management-ARRAY['version','revision','mode','scopes','last_run']::text[]='{}'::jsonb END
   AND CASE WHEN jsonb_typeof(procurement_management->'scopes')='array'
     THEN jsonb_array_length(procurement_management->'scopes') BETWEEN 1 AND 100 ELSE false END))
) IS TRUE));
