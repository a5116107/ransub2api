-- Run on the upgraded primary after draining all writers and consumers.
-- Only [] means the database checks passed. Treat any error as inconclusive.
BEGIN READ ONLY;
SET LOCAL lock_timeout = '3s';
SET LOCAL statement_timeout = '30s';
SELECT COALESCE(jsonb_agg(reason ORDER BY reason), '[]'::jsonb)
FROM (VALUES
    ('standby', pg_is_in_recovery()),
    ('funding_enabled', EXISTS (SELECT 1 FROM settings WHERE key IN
        ('teams_enabled','agent_reseller_enabled','subsites_enabled') AND value='true')),
    ('app_keys', EXISTS (SELECT 1 FROM api_keys WHERE key LIKE 'app:%' AND deleted_at IS NULL)),
    ('team_keys', EXISTS (SELECT 1 FROM api_keys WHERE team_id IS NOT NULL AND deleted_at IS NULL)),
    ('account_restrictions', EXISTS (SELECT 1 FROM api_keys WHERE deleted_at IS NULL AND allowed_account_ids <> '[]'::jsonb)),
    ('subsite_users', EXISTS (SELECT 1 FROM users WHERE subsite_id IS NOT NULL AND deleted_at IS NULL)),
    ('team_frozen', EXISTS (SELECT 1 FROM teams WHERE frozen_balance <> 0)),
    ('personal_frozen', EXISTS (SELECT 1 FROM users WHERE frozen_balance <> 0)),
    ('team_leases', EXISTS (SELECT 1 FROM team_request_leases)),
    ('personal_leases', EXISTS (SELECT 1 FROM personal_transfer_leases)),
    -- A stale DELETE is still pending. Legacy workers recover every mutation as a PATCH.
    ('gemini_cache_mutations', EXISTS (SELECT 1 FROM gemini_cached_contents
        WHERE mutation_token IS NOT NULL AND deleted_at IS NULL)),
    ('billing_events', EXISTS (SELECT 1 FROM usage_billing_events WHERE state NOT IN ('complete','legacy'))),
    ('settlements', EXISTS (SELECT 1 FROM billing_balance_settlements)),
    ('pending_balance', EXISTS (SELECT 1 FROM billing_balance_pending WHERE event_count <> 0 OR amount_usd <> 0)),
    ('agent_pending', EXISTS (SELECT 1 FROM agent_usage_settlements WHERE settlement_status='pending')),
    -- Terminal charges still need a cache acknowledgement before a legacy restart.
    ('video_precharges', EXISTS (SELECT 1 FROM video_precharges
        WHERE state NOT IN ('settled','refunded') OR final_at IS NULL OR cache_dirty)),
    ('held_funds', EXISTS (SELECT 1 FROM batch_image_money_holds WHERE state='held')),
    -- Match IsTerminalBatchImageJobStatus. A terminal job can still own a lease.
    ('unfinished_jobs', EXISTS (SELECT 1 FROM batch_image_jobs
        WHERE status NOT IN ('completed','failed','cancelled','output_deleted'))),
    ('batch_key_leases', EXISTS (SELECT 1 FROM batch_image_jobs WHERE upstream_key_released_at IS NULL
        AND (upstream_key_lease IS NOT NULL OR upstream_key_terminal_at IS NOT NULL)))
) AS checks(reason, blocked) WHERE blocked;
COMMIT;
