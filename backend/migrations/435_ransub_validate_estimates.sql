-- 435 uses IF NOT EXISTS. Reject an incompatible existing estimate without
-- rewriting balances or treating an estimate as a proven reservation.
DO $$
DECLARE
    leases constant regclass := 'personal_transfer_leases'::regclass;
BEGIN
    LOCK TABLE personal_transfer_leases IN ACCESS EXCLUSIVE MODE;
    IF NOT EXISTS (
        SELECT FROM pg_attribute WHERE attrelid=leases AND attname='estimated_amount'
          AND NOT attisdropped AND NOT attnotnull AND NOT atthasdef AND attgenerated=''
          AND format_type(atttypid,atttypmod)='numeric(20,8)'
    ) THEN
        RAISE EXCEPTION 'incompatible personal_transfer_leases.estimated_amount shape';
    END IF;

    -- Compare expressions parsed by the same server, not substrings of SQL.
    ALTER TABLE personal_transfer_leases ADD CONSTRAINT ransub_expected_estimate
        CHECK (estimated_amount > 0 AND estimated_amount < 'Infinity'::numeric) NOT VALID;
    IF NOT EXISTS (
        SELECT FROM pg_constraint actual JOIN pg_constraint expected ON actual.conrelid=expected.conrelid
        WHERE actual.conrelid=leases AND expected.conname='ransub_expected_estimate'
          AND actual.contype='c' AND actual.convalidated AND actual.oid<>expected.oid
          AND pg_get_expr(actual.conbin,leases)=pg_get_expr(expected.conbin,leases)
    ) THEN
        RAISE EXCEPTION 'incompatible personal_transfer_leases.estimated_amount check';
    END IF;
    ALTER TABLE personal_transfer_leases DROP CONSTRAINT ransub_expected_estimate;
END $$;
