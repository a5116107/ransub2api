-- A pooled request stays bound to its original account and pool, even after
-- release. Do not silently discard duplicates from an older candidate.
CREATE UNIQUE INDEX regional_primary_slots_pooled_request_uidx
 ON regional_primary_slots (request_id) WHERE upstream_pool_id IS NOT NULL;
