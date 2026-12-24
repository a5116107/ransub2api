package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
)

var _ service.DurableUsageBillingRepository = (*usageBillingRepository)(nil)

func (r *usageBillingRepository) StageUsageBilling(ctx context.Context, cmd *service.UsageBillingCommand, usage *service.UsageLog) error {
	_, err := r.StageUsageBillingForReceipt(ctx, cmd, usage)
	return err
}

func (r *usageBillingRepository) StageUsageBillingForReceipt(ctx context.Context, cmd *service.UsageBillingCommand, usage *service.UsageLog) (bool, error) {
	return r.stageUsageBilling(ctx, cmd, usage, nil)
}

func (r *usageBillingRepository) StageGeminiCacheUsage(ctx context.Context, cmd *service.UsageBillingCommand, usage *service.UsageLog, write *service.GeminiCacheWrite) error {
	if write == nil || write.Record == nil || cmd == nil || write.Record.APIKeyID != cmd.APIKeyID ||
		write.Record.UserID != cmd.UserID || write.Record.AccountID != cmd.AccountID {
		return service.ErrUsageBillingRequestConflict
	}
	if write.Mutation != nil {
		_, err := r.stageUsageBilling(ctx, cmd, usage, write)
		return err
	}
	// INSERT RETURNING runs before commit. Keep the generated identity private
	// until we know the transaction containing both writes actually committed.
	record := *write.Record
	_, err := r.stageUsageBilling(ctx, cmd, usage, &service.GeminiCacheWrite{Record: &record})
	if err == nil {
		*write.Record = record
	}
	return err
}

func (r *usageBillingRepository) stageUsageBilling(ctx context.Context, cmd *service.UsageBillingCommand, usage *service.UsageLog, write *service.GeminiCacheWrite) (bool, error) {
	if cmd == nil || usage == nil || cmd.RequestID == "" || cmd.APIKeyID <= 0 || cmd.UserID <= 0 ||
		usage.RequestID != cmd.RequestID || usage.APIKeyID != cmd.APIKeyID || usage.UserID != cmd.UserID || usage.AccountID != cmd.AccountID {
		return false, service.ErrUsageBillingRequestConflict
	}
	releaseSQL, err := r.admission.acquireSQL(ctx, r.db.Stats().MaxOpenConnections)
	if err != nil {
		return false, err
	}
	defer releaseSQL()
	cmd.Normalize()
	if err := prepareUsageFunding(cmd, usage); err != nil {
		return false, err
	}
	e := service.UsageBillingEvent{Version: 1, Command: *cmd, Usage: *usage}
	// Older consumers ignore unknown JSON fields. Keep plain events readable
	// but require funding-aware consumers for new scoped events.
	if hasUsageFunding(cmd) {
		e.Version = 2
	}
	e.Usage.User, e.Usage.APIKey, e.Usage.Account, e.Usage.Group, e.Usage.Subscription = nil, nil, nil, nil, nil
	if e.Usage.CreatedAt.IsZero() {
		e.Usage.CreatedAt = time.Now().UTC()
	}
	// A matching billing command alone cannot prove that this cache operation
	// committed. Bind the two effects with an opaque, per-transaction receipt.
	envelope := struct {
		service.UsageBillingEvent
		CacheWriteReceipt string `json:"cache_write_receipt,omitempty"`
	}{UsageBillingEvent: e}
	if write != nil {
		envelope.CacheWriteReceipt = uuid.NewString()
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return false, err
	}
	command, err := json.Marshal(e.Command)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	inserted, err := tx.ExecContext(ctx, `INSERT INTO usage_billing_events
		(request_id,api_key_id,request_fingerprint,schema_version,payload,observed_at)
		VALUES($1,$2,$3,$6,$4::jsonb,$5) ON CONFLICT(request_id,api_key_id) DO NOTHING`,
		cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint, string(raw), e.Usage.CreatedAt, e.Version)
	if err != nil {
		return false, err
	}
	n, err := inserted.RowsAffected()
	if err != nil {
		return false, err
	}
	// Serialize new personal liabilities with refunds and deletion. The lease
	// FK alone cannot distinguish a live wallet from a soft-deleted one.
	saleFence := n == 1 && cmd.AgentPricing != nil && cmd.TeamID == nil
	if n == 1 && cmd.TeamID == nil && cmd.BalanceCost > 0 {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT deleted_at IS NULL FROM users WHERE id=$1 FOR KEY SHARE`, cmd.UserID).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) {
			saleFence = false // no parent for the FK; never drop the delivered bill
		} else if err != nil {
			return false, err
		}
		if !active {
			if write != nil {
				return false, service.ErrUserNotFound // roll back the cache operation as a unit
			}
			// Historical claims still go through the normal fingerprint check.
			// Otherwise hold the bill for review, even if the user is restored.
			_, err = tx.ExecContext(ctx, `UPDATE usage_billing_events SET state='blocked',failure_code='wallet_missing'
				WHERE request_id=$1 AND api_key_id=$2 AND NOT EXISTS (
					SELECT 1 FROM usage_billing_dedup WHERE request_id=$1 AND api_key_id=$2
					UNION ALL SELECT 1 FROM usage_billing_dedup_archive WHERE request_id=$1 AND api_key_id=$2
				)`, cmd.RequestID, cmd.APIKeyID)
			if err != nil {
				return false, err
			}
		}
	}
	if write != nil {
		if n != 1 {
			return false, service.ErrUsageBillingRequestConflict
		}
		if err = write.Apply(ctx, &geminiCachedContentRepository{sql: tx, charge: cmd}); err != nil {
			return false, err
		}
	}
	if saleFence {
		if _, err = tx.ExecContext(ctx, `INSERT INTO personal_transfer_leases(id,user_id) VALUES($1,$2)`,
			gatewaySaleJournalLease(cmd), cmd.UserID); err != nil {
			return false, err
		}
	}
	// Keep the first immutable usage snapshot. Repeated delivery may observe a
	// later wall clock, but must never change the command, owner or monetary basis.
	const sameCommand = `SELECT schema_version IN (1,$5) AND request_fingerprint=$3 AND ((payload->'command')-'PlatformUsageAt')=($4::jsonb-'PlatformUsageAt')
        FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`
	query := sameCommand
	args := []any{cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint, string(command), e.Version}
	if write != nil {
		query += ` AND payload->>'cache_write_receipt'=$6`
		args = append(args, envelope.CacheWriteReceipt)
	}
	var same bool
	err = tx.QueryRowContext(ctx, query, args...).Scan(&same)
	if err != nil {
		return false, err
	}
	if !same {
		return false, service.ErrUsageBillingRequestConflict
	}
	if err = tx.Commit(); err == nil {
		return n == 1, nil
	}
	// A lost COMMIT response is not proof of rollback. Check a fresh connection
	// before returning; do not re-run either the model or a monetary operation.
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var stored bool
	checkErr := r.db.QueryRowContext(check, query, args...).Scan(&stored)
	if checkErr == nil && stored {
		// Another transaction could have inserted the same command after a
		// rollback. The read proves the command exists, not who created it.
		return false, nil
	}
	return false, errors.Join(service.ErrUsageBillingOutcomeUnknown, err, checkErr)
}

func validateUsageBillingEvent(e *service.UsageBillingEvent, key service.UsageBillingEventKey, fingerprint string) error {
	if e.Version != 1 && (e.Version != 2 || !hasUsageFunding(&e.Command)) {
		return service.ErrUsageBillingEventVersion
	}
	c, u := &e.Command, &e.Usage
	if c.RequestID != key.RequestID || c.APIKeyID != key.APIKeyID || c.RequestFingerprint != fingerprint ||
		u.RequestID != c.RequestID || u.APIKeyID != c.APIKeyID || u.UserID != c.UserID || u.AccountID != c.AccountID ||
		u.CreatedAt.IsZero() || u.User != nil || u.APIKey != nil || u.Account != nil || u.Group != nil || u.Subscription != nil {
		return service.ErrUsageBillingRequestConflict
	}
	return prepareUsageFunding(c, u)
}

func (r *usageBillingRepository) ApplyStagedUsageBilling(ctx context.Context, key service.UsageBillingEventKey) (_ *service.UsageBillingRecovery, err error) {
	return r.settleStagedUsageBilling(ctx, key, false)
}

// RecoverStagedUsageBilling lets the serial recovery worker move past a wallet
// with in-flight work. The durable event stays available for a later cycle.
func (r *usageBillingRepository) RecoverStagedUsageBilling(ctx context.Context, key service.UsageBillingEventKey) (*service.UsageBillingRecovery, error) {
	return r.settleStagedUsageBilling(ctx, key, true)
}

func (r *usageBillingRepository) settleStagedUsageBilling(ctx context.Context, key service.UsageBillingEventKey, recovery bool) (*service.UsageBillingRecovery, error) {
	// Use the immutable staged owner for both live delivery and recovery. This
	// indexed lookup releases its connection before a hot wallet starts waiting.
	var owner string
	releaseSQL, err := r.admission.acquireSQL(ctx, r.db.Stats().MaxOpenConnections)
	if err != nil {
		return nil, err
	}
	err = r.db.QueryRowContext(ctx, `SELECT COALESCE(payload #>> '{command,UserID}', '')
		FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2`, key.RequestID, key.APIKeyID).Scan(&owner)
	releaseSQL()
	if err != nil {
		return nil, err
	}
	out, err := r.stagedLanes.apply(ctx, owner, key, r, recovery)
	if errors.Is(err, errStagedBillingOwnerBusy) {
		if release, ok := r.admission.trySQL(r.db.Stats().MaxOpenConnections); ok {
			defer release()
			_, err = r.db.ExecContext(ctx, `WITH due AS (
				SELECT request_id,api_key_id FROM usage_billing_events
				WHERE request_id=$1 AND api_key_id=$2 AND state IN ('pending','applied') AND next_attempt_at<=NOW()
				FOR UPDATE SKIP LOCKED
			) UPDATE usage_billing_events e SET next_attempt_at=NOW()+INTERVAL '1 second'
			FROM due WHERE e.request_id=due.request_id AND e.api_key_id=due.api_key_id`, key.RequestID, key.APIKeyID)
			return nil, err
		}
		return nil, nil
	}
	return out, err
}

func (r *usageBillingRepository) applyStagedUsageBillingOne(ctx context.Context, key service.UsageBillingEventKey, owner string) (_ *service.UsageBillingRecovery, err error) {
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	defer func() {
		if err == nil {
			return
		}
		// An admission failure holds no SQL permit. Retry metadata is best-effort;
		// leave the durable event pending when all permits are already occupied.
		if release == nil {
			retryRelease, ok := r.admission.trySQL(r.db.Stats().MaxOpenConnections)
			if !ok {
				return
			}
			defer retryRelease()
		}
		code, state := "apply_failed", "pending"
		if errors.Is(err, service.ErrUsageBillingRequestConflict) || errors.Is(err, service.ErrUsageBillingEventVersion) {
			code, state = "identity_or_version_conflict", "blocked"
		}
		retry, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		// No monetary mutation here. Only schedule a still-pending event; never
		// overwrite an applied/complete result after an ambiguous commit.
		_, _ = r.db.ExecContext(retry, `UPDATE usage_billing_events SET state=$3,failure_code=$4,
			attempts=attempts+1,next_attempt_at=NOW()+INTERVAL '30 seconds'
			WHERE request_id=$1 AND api_key_id=$2 AND state='pending'`, key.RequestID, key.APIKeyID, state, code)
	}()
	// Admission can consume the recovery cycle's deadline before a transaction
	// starts. Back off that pending event too, so the next cycle can move on.
	release, err = r.admission.acquire(ctx, owner, r.db.Stats().MaxOpenConnections)
	if err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var raw, resultRaw []byte
	var state, fingerprint string
	var version int
	if err = tx.QueryRowContext(ctx, `SELECT schema_version,payload,state,result,request_fingerprint
		FROM usage_billing_events WHERE request_id=$1 AND api_key_id=$2 FOR UPDATE`, key.RequestID, key.APIKeyID).
		Scan(&version, &raw, &state, &resultRaw, &fingerprint); err != nil {
		return nil, err
	}
	recovered := &service.UsageBillingRecovery{}
	if err = json.Unmarshal(raw, &recovered.Event); err != nil {
		return nil, err
	}
	if version != recovered.Event.Version {
		return nil, service.ErrUsageBillingEventVersion
	}
	if err = validateUsageBillingEvent(&recovered.Event, key, fingerprint); err != nil {
		return nil, err
	}
	if state == "applied" || state == "complete" || state == "legacy" {
		if len(resultRaw) > 0 {
			if err = json.Unmarshal(resultRaw, &recovered.Result); err != nil {
				return nil, err
			}
		}
		recovered.Settled = state != "legacy" && recovered.Result.Applied
		recovered.Result.Applied = false
		recovered.NeedsCache = state == "applied"
		return recovered, nil
	}
	if state != "pending" {
		return nil, service.ErrUsageBillingRequestConflict
	}
	cmd := &recovered.Event.Command
	applied, err := r.claimUsageBillingKey(ctx, tx, cmd)
	if err != nil {
		return nil, err
	}
	if !applied {
		// An old hot/archive claim may predate this journal. Do not reconstruct
		// or alter historical usage or reapply its post-commit monetary effects.
		if err := releaseGatewaySaleJournalLease(ctx, tx, cmd); err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE usage_billing_events SET state='legacy',completed_at=NOW(),result='{}'
			WHERE request_id=$1 AND api_key_id=$2`, key.RequestID, key.APIKeyID)
		if err != nil {
			return nil, err
		}
		return recovered, tx.Commit()
	}
	var existing bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM usage_logs WHERE request_id=$1 AND api_key_id=$2)`, key.RequestID, key.APIKeyID).Scan(&existing); err != nil {
		return nil, err
	}
	if existing {
		// A pre-existing usage row without our committed claim is not authority
		// to back-charge an old failed/zero-cost request automatically.
		return nil, service.ErrUsageBillingRequestConflict
	}
	recovered.Result.Applied = true
	if err = r.applyUsageBillingEffects(ctx, tx, cmd, &recovered.Result); err != nil {
		return nil, err
	}
	if err = insertUsageBillingQuote(ctx, tx, cmd, false); err != nil {
		return nil, err
	}
	if err = execUsageLogInsertNoResult(ctx, tx, prepareUsageLogInsert(&recovered.Event.Usage)); err != nil {
		return nil, err
	}
	encodedResult, err := json.Marshal(recovered.Result)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE usage_billing_events SET state='applied',result=$3::jsonb,
		applied_at=NOW(),failure_code=NULL,next_attempt_at=NOW() WHERE request_id=$1 AND api_key_id=$2`,
		key.RequestID, key.APIKeyID, string(encodedResult))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err == nil {
		recovered.Settled = true
		recovered.NeedsCache = true
		return recovered, nil
	}
	// Inspect durable evidence before any replay. A later retry takes the row
	// lock again, so even a transaction still resolving here cannot double debit.
	check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var committedState string
	var committedResult []byte
	checkErr := r.db.QueryRowContext(check, `SELECT state,result FROM usage_billing_events
		WHERE request_id=$1 AND api_key_id=$2`, key.RequestID, key.APIKeyID).Scan(&committedState, &committedResult)
	if checkErr == nil && (committedState == "applied" || committedState == "complete") {
		if checkErr = json.Unmarshal(committedResult, &recovered.Result); checkErr == nil {
			recovered.Settled = recovered.Result.Applied
			recovered.Result.Applied = false
			recovered.NeedsCache = committedState == "applied"
			return recovered, nil
		}
	}
	return nil, errors.Join(service.ErrUsageBillingOutcomeUnknown, err, checkErr)
}

func (r *usageBillingRepository) AcknowledgeUsageBillingCache(ctx context.Context, key service.UsageBillingEventKey) error {
	release, err := r.admission.acquireSQL(ctx, r.db.Stats().MaxOpenConnections)
	if err != nil {
		return err
	}
	defer release()
	_, err = r.db.ExecContext(ctx, `UPDATE usage_billing_events SET state='complete',completed_at=NOW(),failure_code=NULL
		WHERE request_id=$1 AND api_key_id=$2 AND state='applied'`, key.RequestID, key.APIKeyID)
	return err
}

func (r *usageBillingRepository) DeferUsageBillingCache(ctx context.Context, key service.UsageBillingEventKey) error {
	release, ok := r.admission.trySQL(r.db.Stats().MaxOpenConnections)
	if !ok {
		return nil
	}
	defer release()
	_, err := r.db.ExecContext(ctx, `UPDATE usage_billing_events SET next_attempt_at=NOW()+INTERVAL '30 seconds',
		attempts=attempts+1,failure_code='cache_invalidation_failed' WHERE request_id=$1 AND api_key_id=$2 AND state='applied'`, key.RequestID, key.APIKeyID)
	return err
}
