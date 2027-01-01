package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (c *regionalConcurrencyCache) LiveMediaAuthority() string {
	return c.persistentUpstreamKeyAuthority()
}

func (c *regionalConcurrencyCache) validLiveKey(key *service.PersistentUpstreamKeyLease) bool {
	return key.Validate() == nil && key.Authority == c.persistentUpstreamKeyAuthority() && strings.HasPrefix(key.Member, "live:")
}

// Media belongs to the original SQL handoff, not to whoever submits a later
// close notification. Match identifiers as text to avoid rounding JSON IDs.
const liveMediaOwner = `region_id=$1 AND lease_id=$2
 AND identity->'_account_released' IS DISTINCT FROM 'true'::jsonb
 AND identity->>'AccountID'=$3::bigint::text AND identity->>'UserID'=$4::bigint::text AND identity->>'APIKeyID'=$5::bigint::text`

// Acquire all limited credentials and bind their generated member in a
// single transaction. A crash or failure on any credential leaves no orphan.
func (c *regionalConcurrencyCache) acquireLiveMediaKey(ctx context.Context, owner *service.LiveCallRecord, key *service.PersistentUpstreamKeyLease, revision int64, digest string) (*service.PersistentUpstreamKeyLease, error) {
	if c.runtimeFailed.Load() {
		return nil, service.ErrUpstreamKeyPolicy
	}
	tx, err := c.database().BeginTx(ctx, nil)
	if err != nil {
		return nil, service.ErrUpstreamKeyPolicy
	}
	defer func() { _ = tx.Rollback() }()
	if c.primary != nil && c.primary.GrantGuard != nil {
		if err := c.primary.GrantGuard(ctx, tx); err != nil {
			return nil, service.ErrUpstreamKeyPolicy
		}
	}
	for _, fp := range key.Fingerprints {
		resource, limited, err := c.upstreamKeyResourceTx(ctx, tx, revision, digest, fp)
		if limited && errors.Is(err, slots.ErrUnavailable) {
			return nil, service.ErrUpstreamKeyCapacity
		}
		if err != nil {
			return nil, service.ErrUpstreamKeyPolicy
		}
		if limited {
			key.Resources = append(key.Resources, service.PersistentUpstreamKeyResource{Fingerprint: fp, ResourceID: resource.ID})
		}
	}
	if len(key.Resources) == 0 {
		return nil, nil
	}
	if !c.validLiveKey(key) {
		return nil, service.ErrUpstreamKeyPolicy
	}
	raw, err := json.Marshal(key)
	if err != nil {
		return nil, err
	}
	// Same order as cleanup: handoff before sorted upstream budgets.
	err = checkLiveMediaWrite(tx.ExecContext(ctx, `UPDATE regional_live_handoffs
 SET identity=jsonb_set(identity,'{_media_key}',$6::jsonb)
 WHERE `+liveMediaOwner+` AND state='active' AND NOT (identity ? '_media_key')`,
		c.region(), owner.LeaseID, owner.AccountID, owner.UserID, owner.APIKeyID, string(raw)))
	if err != nil {
		return nil, errors.Join(service.ErrUpstreamKeyPolicy, err)
	}
	for _, resource := range sortedMediaKeys(key.Resources) {
		ok, err := c.acquireTx(ctx, tx, slots.Resource{Kind: "upstream_key", ID: resource.ResourceID, Fingerprint: resource.Fingerprint}, key.Member, 0)
		if err != nil {
			return nil, service.ErrUpstreamKeyPolicy
		}
		if !ok {
			return nil, service.ErrUpstreamKeyCapacity
		}
	}
	if err := tx.Commit(); err != nil {
		// The caller has not sent anything and can reconcile this exact member.
		return key, errors.Join(service.ErrUpstreamKeyPolicy, err)
	}
	return key, nil
}

func checkLiveMediaWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return slots.ErrConflict
	}
	return err
}

// Commit the receipt before waiting on the handoff or budgets. The queue
// carries only the owner IDs, not a second copy of the Key or call data.
func (c *regionalConcurrencyCache) FinishLiveMedia(ctx context.Context, record *service.LiveCallRecord, confirmed bool) error {
	return c.queueLiveMedia(ctx, record, confirmed, liveMediaFinish)
}

// Only a foreground, explicit refusal can preserve the joint seats for a
// retry. After a restart no SDP retry is running, so replay ends the lease.
func (c *regionalConcurrencyCache) RejectLiveMediaKey(ctx context.Context, record *service.LiveCallRecord) error {
	if record == nil || record.UpstreamKeyLease == nil {
		return slots.ErrConflict
	}
	return c.queueLiveMedia(ctx, record, true, liveMediaReject)
}

func (c *regionalConcurrencyCache) queueLiveMedia(ctx context.Context, record *service.LiveCallRecord, confirmed bool, action liveFinish) error {
	if record == nil || record.MediaAuthority != c.LiveMediaAuthority() {
		return slots.ErrConflict
	}
	r := service.LiveLeaseTransferRequest{AccountID: record.AccountID, UserID: record.UserID, APIKeyID: record.APIKeyID, LeaseID: record.LeaseID}
	var keyJSON any
	if key := record.UpstreamKeyLease; key != nil {
		if !c.validLiveKey(key) {
			return service.ErrUpstreamKeyPolicy
		}
		raw, err := json.Marshal(key)
		if err != nil {
			return err
		}
		keyJSON = string(raw)
	}
	// A foreground rejection still owns the right to retry the SDP. Its
	// cleanup deadline exceeds the bounded foreground transaction timeout.
	grace := 0
	if action == liveMediaReject {
		grace = liveLeaseTTLSeconds
	}
	err := checkLiveMediaWrite(c.database().ExecContext(ctx, `INSERT INTO regional_live_media_receipts AS pending
 (region_id,lease_id,account_id,user_id,api_key_id,confirmed,retry_at)
 SELECT region_id,lease_id,$3::bigint,$4::bigint,$5::bigint,$7,clock_timestamp()+make_interval(secs=>$8) FROM regional_live_handoffs
 WHERE `+liveMediaOwner+` AND state IN ('active','closed')
 AND (identity->'_media_key' IS NOT DISTINCT FROM $6::jsonb OR (state='closed' AND NOT (identity ? '_media_unconfirmed')))
 ON CONFLICT (region_id,lease_id) DO UPDATE SET confirmed=pending.confirmed OR excluded.confirmed
 WHERE pending.account_id=excluded.account_id AND pending.user_id=excluded.user_id AND pending.api_key_id=excluded.api_key_id`,
		c.region(), r.LeaseID, r.AccountID, r.UserID, r.APIKeyID, keyJSON, confirmed, grace))
	if err != nil {
		return err
	}
	return c.finishLive(ctx, r, action)
}

// A detached attempt no longer owns media, but still holds the downstream
// user and Key until migration, terminal release, or orphan recovery.
func (c *regionalConcurrencyCache) clearDetachedLive(ctx context.Context, tx *sql.Tx, old service.LiveLeaseTransferRequest) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM regional_live_media_receipts
 WHERE region_id=$1 AND lease_id=$2 AND account_id=$3 AND user_id=$4 AND api_key_id=$5 AND confirmed`,
		c.region(), old.LeaseID, old.AccountID, old.UserID, old.APIKeyID)
	return err
}

// The handoff and sorted budgets are locked. Failed releases roll back the
// deletion too. A concurrent consumer can win only after closing this owner.
func (c *regionalConcurrencyCache) consumeLiveReceipt(ctx context.Context, tx *sql.Tx, r service.LiveLeaseTransferRequest, state string, rejecting bool) error {
	var raw []byte
	var confirmed, done bool
	err := tx.QueryRowContext(ctx, `DELETE FROM regional_live_media_receipts p USING regional_live_handoffs h
 WHERE p.region_id=$1 AND p.lease_id=$2 AND p.account_id=$3 AND p.user_id=$4 AND p.api_key_id=$5
 AND h.region_id=p.region_id AND h.lease_id=p.lease_id
 RETURNING p.confirmed,h.state='closed' AND NOT (h.identity ? '_media_unconfirmed'),h.identity->'_media_key'`,
		c.region(), r.LeaseID, r.AccountID, r.UserID, r.APIKeyID).Scan(&confirmed, &done, &raw)
	if errors.Is(err, sql.ErrNoRows) && state == "closed" {
		return nil
	}
	if err != nil || done {
		return err
	}
	if rejecting && (!confirmed || raw == nil || state != "active") {
		return slots.ErrConflict
	}
	if !confirmed {
		// Retire local seats but retain the media fence and exact Key member.
		_, err = tx.ExecContext(ctx, `UPDATE regional_live_handoffs SET state='closed',
 identity=jsonb_set(identity,'{_media_unconfirmed}','true') WHERE region_id=$1 AND lease_id=$2 AND state='active'`, c.region(), r.LeaseID)
		return err
	}
	if raw != nil {
		var key service.PersistentUpstreamKeyLease
		if json.Unmarshal(raw, &key) != nil || !c.validLiveKey(&key) {
			return service.ErrUpstreamKeyPolicy
		}
		if err := c.releaseMediaKeyTx(ctx, tx, &key); err != nil {
			return err
		}
	}
	if rejecting {
		return nil // finishLive detaches the account and clears its binding.
	}
	return checkLiveMediaWrite(tx.ExecContext(ctx, `UPDATE regional_live_handoffs
 SET state='closed',identity=identity-'_media_unconfirmed'-'_media_key' WHERE region_id=$1 AND lease_id=$2`, c.region(), r.LeaseID))
}

// Claim a bounded batch in a separate statement. Do not retain a connection
// or lock the receipt while waiting for a handoff. Postpone blocked owners so
// the next runtime cycle can still make progress on unrelated accounts.
func (c *regionalConcurrencyCache) recoverLiveMedia(ctx context.Context) error {
	rows, err := c.database().QueryContext(ctx, `WITH due AS (
 SELECT lease_id FROM regional_live_media_receipts WHERE region_id=$1 AND retry_at<=now()
 ORDER BY retry_at,lease_id LIMIT 8 FOR UPDATE SKIP LOCKED)
 UPDATE regional_live_media_receipts p SET retry_at=now()+interval '30 seconds' FROM due
 WHERE p.region_id=$1 AND p.lease_id=due.lease_id RETURNING p.lease_id,p.account_id,p.user_id,p.api_key_id`, c.region())
	if err != nil {
		return err
	}
	defer rows.Close()
	var batch []service.LiveLeaseTransferRequest
	for rows.Next() {
		var r service.LiveLeaseTransferRequest
		if err := rows.Scan(&r.LeaseID, &r.AccountID, &r.UserID, &r.APIKeyID); err != nil {
			return err
		}
		batch = append(batch, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var failed error
	for _, r := range batch {
		if err := ctx.Err(); err != nil {
			return errors.Join(failed, err)
		}
		attempt, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		err = c.finishLive(attempt, r, liveMediaReplay)
		cancel()
		failed = errors.Join(failed, err)
	}
	return failed
}
