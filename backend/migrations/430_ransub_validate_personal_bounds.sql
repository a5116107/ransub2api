-- 429 preserves existing columns. Reject drift before an older installation
-- can round a reservation or admit an unclassified lease. Never rewrite money.
DO $$
DECLARE
    leases constant regclass := 'personal_transfer_leases'::regclass;
    expected record;
    existing text;
    expression text;
BEGIN
    LOCK TABLE personal_transfer_leases IN ACCESS EXCLUSIVE MODE;
    IF (SELECT count(*) FROM pg_attribute a
        LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
        WHERE a.attrelid=leases AND NOT a.attisdropped AND a.attgenerated=''
          AND ((a.attname='funding_state' AND a.atttypid='text'::regtype AND a.attnotnull
                AND pg_get_expr(d.adbin,d.adrelid)='''legacy''::text')
            OR (a.attname='reserved_amount' AND NOT a.attnotnull AND NOT a.atthasdef
                AND format_type(a.atttypid,a.atttypmod)='numeric(20,8)'))) <> 2 THEN
        RAISE EXCEPTION 'incompatible personal transfer columns';
    END IF;

    -- Compare parsed expressions on this server. NOT VALID avoids rescanning
    -- the table for checks already validated by 429 or the upstream migration.
    FOR expected IN SELECT * FROM (VALUES
        ('personal_transfer_leases_funding_state_check', $c$funding_state IN ('legacy','active','bounded','review')$c$),
        ('personal_transfer_leases_reserved_amount_check', $c$reserved_amount >= 0 AND reserved_amount < 'Infinity'::numeric$c$),
        ('personal_transfer_bound', $c$(funding_state = 'bounded') = (reserved_amount IS NOT NULL)$c$)
    ) AS checks(name, predicate) LOOP
        EXECUTE format('ALTER TABLE personal_transfer_leases ADD CONSTRAINT ransub_expected_check CHECK (%s) NOT VALID', expected.predicate);
        SELECT pg_get_expr(conbin,conrelid) INTO expression FROM pg_constraint
        WHERE conrelid=leases AND conname='ransub_expected_check';
        SELECT conname INTO existing FROM pg_constraint
        WHERE conrelid=leases AND conname<>'ransub_expected_check' AND contype='c'
          AND pg_get_expr(conbin,conrelid)=expression
        ORDER BY (conname=expected.name) DESC, convalidated DESC LIMIT 1;
        IF existing IS DISTINCT FROM expected.name AND EXISTS (
            SELECT 1 FROM pg_constraint WHERE conrelid=leases AND conname=expected.name
        ) THEN
            RAISE EXCEPTION 'incompatible personal transfer constraint %', expected.name;
        END IF;
        IF existing IS NULL THEN
            EXECUTE format('ALTER TABLE personal_transfer_leases RENAME CONSTRAINT ransub_expected_check TO %I', expected.name);
            existing := expected.name;
        ELSE
            ALTER TABLE personal_transfer_leases DROP CONSTRAINT ransub_expected_check;
        END IF;
        EXECUTE format('ALTER TABLE personal_transfer_leases VALIDATE CONSTRAINT %I', existing);
    END LOOP;
END $$;
