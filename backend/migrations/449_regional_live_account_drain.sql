-- Keep only active and unconfirmed media owners on the admission path.
-- Text comparison preserves BIGINT identities and never casts old payloads.
CREATE INDEX regional_live_handoffs_active_account_idx
 ON regional_live_handoffs ((identity->>'AccountID'))
 WHERE state='active' OR identity->'_media_unconfirmed'='true'::jsonb;
