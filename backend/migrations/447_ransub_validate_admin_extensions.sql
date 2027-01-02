-- The upstream 439/441 files use IF NOT EXISTS. Compare the server's own
-- parsed defaults and checks so a same-name legacy object cannot silently win.
CREATE TEMP TABLE ransub_admin_shape (
    browser_hash text,
    stream_only boolean NOT NULL DEFAULT false,
    admin_password_hash text NOT NULL DEFAULT '',
    opening_fee_amount numeric(12,2) NOT NULL DEFAULT 0,
    opening_fee_status text NOT NULL DEFAULT 'none' CHECK (opening_fee_status IN ('none','charged','refunded')),
    opening_fee_charged_at timestamptz,
    opening_fee_refunded_at timestamptz,
    domain_kind text NOT NULL DEFAULT 'custom' CHECK (domain_kind IN ('custom','platform'))
) ON COMMIT DROP;

DO $$
DECLARE
    col record;
BEGIN
    FOR col IN
        SELECT a.*, pg_get_expr(d.adbin,d.adrelid) AS default_value,
            CASE a.attname
                WHEN 'browser_hash' THEN 'oauth_app_sessions'::regclass
                WHEN 'stream_only' THEN 'accounts'::regclass
                WHEN 'domain_kind' THEN 'subsite_domains'::regclass
                ELSE 'subsites'::regclass
            END AS target
        FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
        WHERE a.attrelid='pg_temp.ransub_admin_shape'::regclass AND a.attnum>0
        ORDER BY a.attnum
    LOOP
        IF NOT EXISTS (
            SELECT FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
            WHERE a.attrelid=col.target AND a.attname=col.attname AND NOT a.attisdropped
              AND (a.atttypid,a.atttypmod,a.attnotnull,a.attgenerated,a.attcollation) =
                  (col.atttypid,col.atttypmod,col.attnotnull,col.attgenerated,col.attcollation)
              AND pg_get_expr(d.adbin,d.adrelid) IS NOT DISTINCT FROM col.default_value
              -- Compare both ways: a second CHECK could forbid every legal
              -- non-default value even when the expected CHECK is present.
              AND ARRAY(SELECT pg_get_constraintdef(c.oid) FROM pg_constraint c
                        WHERE c.conrelid=a.attrelid AND c.contype='c' AND a.attnum=ANY(c.conkey) ORDER BY 1)
                = ARRAY(SELECT pg_get_constraintdef(c.oid) FROM pg_constraint c
                        WHERE c.conrelid=col.attrelid AND c.contype='c' AND col.attnum=ANY(c.conkey) ORDER BY 1)
        ) THEN
            RAISE EXCEPTION 'incompatible %.%', col.target, col.attname;
        END IF;
    END LOOP;

    IF NOT EXISTS (
        SELECT FROM pg_index i JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0]
        WHERE i.indexrelid=to_regclass('oauth_app_browser_hash_idx') AND i.indrelid='oauth_app_sessions'::regclass
          AND i.indisunique AND i.indisvalid AND i.indisready AND i.indimmediate AND i.indnkeyatts=1
          AND a.attname='browser_hash' AND i.indcollation[0]=a.attcollation
          AND pg_get_expr(i.indpred,i.indrelid)='(browser_hash IS NOT NULL)'
    ) THEN
        RAISE EXCEPTION 'incompatible oauth_app_browser_hash_idx';
    END IF;
END $$;
