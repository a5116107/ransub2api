-- Local close and upstream end can arrive while the handoff is locked. Persist
-- without a foreign-key lock on that row; the consumer rechecks the owner.
CREATE TABLE regional_live_media_receipts (
    region_id TEXT NOT NULL,
    lease_id VARCHAR(128) NOT NULL,
    account_id BIGINT NOT NULL CHECK (account_id > 0),
    user_id BIGINT NOT NULL CHECK (user_id > 0),
    api_key_id BIGINT NOT NULL CHECK (api_key_id > 0),
    confirmed BOOLEAN NOT NULL,
    retry_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (region_id, lease_id)
);
CREATE INDEX regional_live_media_receipts_due_idx
    ON regional_live_media_receipts (region_id, retry_at, lease_id);
