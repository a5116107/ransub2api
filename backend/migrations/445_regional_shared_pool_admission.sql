ALTER TABLE regional_slot_budgets DROP CONSTRAINT regional_slot_budgets_kind_check;
ALTER TABLE regional_slot_budgets ADD CONSTRAINT regional_slot_budgets_kind_check
 CHECK (kind IN ('account','user','api_key','upstream_key','upstream_pool'));

-- Preserve the admitted pool independently of later edits to accounts.extra.
ALTER TABLE regional_primary_slots ADD COLUMN upstream_pool_id BIGINT
 CHECK (upstream_pool_id IS NULL OR (kind='account' AND upstream_pool_id > 0));
CREATE INDEX regional_primary_slots_active_account_idx
 ON regional_primary_slots (resource_id,upstream_pool_id) WHERE kind='account' AND NOT released;
