-- Cache-only receipts: the debit and canonical usage already committed.
-- Independent of ledger retention and key/user deletes; never replay a charge.
CREATE TABLE billing_direct_balance_cache (
    usage_log_id bigint PRIMARY KEY,
    user_id bigint NOT NULL,
    next_attempt_at timestamptz NOT NULL DEFAULT (now() + interval '2 seconds')
);
CREATE INDEX billing_direct_balance_cache_due_idx
    ON billing_direct_balance_cache(next_attempt_at, usage_log_id);
