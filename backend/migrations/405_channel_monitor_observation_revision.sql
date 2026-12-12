-- Private V1 scheduling provenance, not a health verdict or model identity.
-- Legacy observations stay unknown; only a new fenced terminal completion
-- records its current schedule generation. Configuration saves advance that
-- generation through the existing trigger, so no trigger replacement is needed.
ALTER TABLE channel_monitor_probe_claims
    ADD COLUMN IF NOT EXISTS last_observation_revision BIGINT;

DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid='channel_monitor_probe_claims'::regclass
                     AND conname='channel_monitor_observation_revision_nonnegative') THEN
        ALTER TABLE channel_monitor_probe_claims
            ADD CONSTRAINT channel_monitor_observation_revision_nonnegative
            CHECK (last_observation_revision IS NULL OR last_observation_revision >= 0);
    END IF;
END $$;

-- Application rollback may retain this column. To remove it, first drain all
-- upgraded V1 workers, then drop only this constraint and column. Monitors,
-- history, configuration generations, leases and all billing data stay intact.
