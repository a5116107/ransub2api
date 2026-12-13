-- Do not backfill closed credential intervals or any historical group.
-- Keep receipts out of the shared diagnostic JSON, including on app rollback.
ALTER TABLE request_timing_details ADD COLUMN provider_usage_receipt JSONB;

-- Serialize with the existing account provenance triggers.
LOCK TABLE accounts IN SHARE ROW EXCLUSIVE MODE;
ALTER TABLE provider_profit_account_source_history ADD COLUMN credential_fingerprint TEXT;
-- Provider imports normalize keys before saving. Do not rewrite old account
-- credentials to match a fingerprint observed on a different wire request.
UPDATE provider_profit_account_source_history h
SET credential_fingerprint=encode(sha256(convert_to(a.credentials->>'api_key','UTF8')),'hex')
FROM accounts a
WHERE h.account_id=a.id AND h.effective_until IS NULL AND h.identity_from IS NOT NULL
  AND NULLIF(a.credentials->>'api_key','') IS NOT NULL;

-- Fill the digest in the same transaction as each new provenance interval.
CREATE OR REPLACE FUNCTION provider_profit_record_source() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE t timestamptz := clock_timestamp();
BEGIN
    IF TG_OP <> 'INSERT' THEN
        UPDATE provider_profit_account_source_history SET effective_until=t
        WHERE account_id=OLD.id AND effective_until IS NULL;
    END IF;
    IF TG_OP <> 'DELETE' THEN
        -- A credential edit underneath an unchanged import closes the proof.
        IF TG_OP='UPDATE' AND (OLD.extra#>>'{provider_binding,provider_id}',OLD.extra#>>'{provider_binding,key_id}',OLD.extra#>>'{provider_binding,provider_revision}')
            IS NOT DISTINCT FROM (NEW.extra#>>'{provider_binding,provider_id}',NEW.extra#>>'{provider_binding,key_id}',NEW.extra#>>'{provider_binding,provider_revision}') THEN
            RETURN NULL;
        END IF;
        INSERT INTO provider_profit_account_source_history(account_id,provider_id,key_id,origin_hash,identity_from,effective_from,credential_fingerprint)
        SELECT NEW.id,s.provider_id,s.key_id,s.origin_hash,s.identity_from,t,
               encode(sha256(convert_to(NEW.credentials->>'api_key','UTF8')),'hex')
        FROM provider_profit_import_source(NEW.extra->'provider_binding',NEW.type,NEW.platform,NEW.credentials->>'base_url') s
        WHERE NULLIF(NEW.credentials->>'api_key','') IS NOT NULL;
    END IF;
    RETURN NULL;
END;
$$;

ALTER TABLE provider_profit_charges
    ADD COLUMN upstream_group_id BIGINT CHECK (upstream_group_id > 0),
    ADD COLUMN upstream_group_model_hash TEXT CHECK (upstream_group_model_hash ~ '^[0-9a-f]{64}$'),
    ADD COLUMN upstream_group_trace_id UUID,
    ADD COLUMN upstream_group_conflict BOOLEAN NOT NULL DEFAULT false,
    ADD CHECK ((upstream_group_id IS NULL) = (upstream_group_model_hash IS NULL)
           AND (upstream_group_id IS NULL) = (upstream_group_trace_id IS NULL));

CREATE OR REPLACE FUNCTION provider_profit_guard_charge_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'provider profit charge evidence is immutable';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['settled_amount','evidence_kind','upstream_group_id','upstream_group_model_hash','upstream_group_trace_id','upstream_group_conflict'])
       IS DISTINCT FROM
       (to_jsonb(OLD) - ARRAY['settled_amount','evidence_kind','upstream_group_id','upstream_group_model_hash','upstream_group_trace_id','upstream_group_conflict'])
       OR (OLD.settled_amount IS NOT NULL AND OLD.settled_amount IS DISTINCT FROM NEW.settled_amount)
       OR ((OLD.upstream_group_id IS NOT NULL OR OLD.upstream_group_conflict)
           AND (OLD.upstream_group_id,OLD.upstream_group_model_hash,OLD.upstream_group_trace_id)
               IS DISTINCT FROM (NEW.upstream_group_id,NEW.upstream_group_model_hash,NEW.upstream_group_trace_id))
       OR (OLD.upstream_group_conflict AND NOT NEW.upstream_group_conflict) THEN
        RAISE EXCEPTION 'provider profit charge evidence is immutable';
    END IF;
    RETURN NEW;
END;
$$;
