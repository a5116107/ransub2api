-- A NULL reservation means there is no proven upper bound. This includes
-- in-flight leases from older binaries. Age never authorizes a release.
ALTER TABLE personal_transfer_leases
    ADD COLUMN IF NOT EXISTS funding_state TEXT NOT NULL DEFAULT 'legacy'
        CHECK (funding_state IN ('legacy', 'active', 'bounded', 'review')),
    ADD COLUMN IF NOT EXISTS reserved_amount NUMERIC(20,8)
        CHECK (reserved_amount >= 0 AND reserved_amount < 'Infinity'::numeric),
    ADD CONSTRAINT ransub_expected_personal_bound
        CHECK ((funding_state = 'bounded') = (reserved_amount IS NOT NULL));

-- An installation can already have the upstream check. Compare PostgreSQL's
-- canonical expressions before retaining it. Any disagreement aborts the DDL.
DO $$
DECLARE
    existing text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO existing FROM pg_constraint
    WHERE conrelid='personal_transfer_leases'::regclass AND conname='personal_transfer_bound';
    IF existing IS NULL THEN
        ALTER TABLE personal_transfer_leases RENAME CONSTRAINT ransub_expected_personal_bound TO personal_transfer_bound;
    ELSIF existing = (SELECT pg_get_constraintdef(oid) FROM pg_constraint
        WHERE conrelid='personal_transfer_leases'::regclass AND conname='ransub_expected_personal_bound') THEN
        ALTER TABLE personal_transfer_leases DROP CONSTRAINT ransub_expected_personal_bound;
    ELSE
        RAISE EXCEPTION 'incompatible personal_transfer_bound';
    END IF;
END $$;
