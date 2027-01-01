-- Active ordinary requests only. The account-first key also serves pool drain
-- and regional close. Permanent cancellation identities stay in migration 280/281.
CREATE TABLE regional_unlimited_account_requests (
 account_id BIGINT NOT NULL CHECK (account_id > 0),
 region_id TEXT NOT NULL,
 request_id VARCHAR(128) NOT NULL CHECK (request_id <> ''),
 epoch VARCHAR(128) NOT NULL,
 instance_id VARCHAR(128) NOT NULL,
 started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (account_id, region_id, request_id)
);
