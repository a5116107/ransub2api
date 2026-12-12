-- Carry native automatic scheduling clocks into the existing physical queue.
-- Old INSERTs remain neutral; the stable statement clock preserves the order
-- of existing rows through the migration. No observation or quota is rewritten.
ALTER TABLE monitoring_probe_budget_waiters
    ADD COLUMN IF NOT EXISTS due_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
    ADD COLUMN IF NOT EXISTS review_due_at TIMESTAMPTZ;

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid='monitoring_probe_budget_waiters'::regclass
                     AND conname='monitoring_probe_waiter_order_finite') THEN
        ALTER TABLE monitoring_probe_budget_waiters
            ADD CONSTRAINT monitoring_probe_waiter_order_finite
            CHECK (isfinite(due_at) AND (review_due_at IS NULL OR isfinite(review_due_at)));
    END IF;
END $$;

-- Old applications can retain these columns. To remove them, first drain all
-- upgraded callers, then DROP CONSTRAINT monitoring_probe_waiter_order_finite
-- and DROP COLUMN review_due_at, DROP COLUMN due_at on this table only.
