package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type geminiCachedContentSQLExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type geminiCachedContentRepository struct {
	sql    geminiCachedContentSQLExecutor
	charge *service.UsageBillingCommand // only in the journal transaction
}

func NewGeminiCachedContentRepository(db *sql.DB) service.GeminiCachedContentRepository {
	return &geminiCachedContentRepository{sql: db}
}

const geminiCachedContentColumns = `id, public_id, user_id, api_key_id, group_id, account_id, upstream_name, model,
 upstream_model, display_name, total_token_count, expire_time, channel_usage, created_at, updated_at, route_fingerprint`

func (r *geminiCachedContentRepository) Create(ctx context.Context, record *service.GeminiCachedContent) error {
	channelUsage, err := json.Marshal(record.ChannelUsage)
	if err != nil {
		return err
	}
	row := r.sql.QueryRowContext(ctx, `
INSERT INTO gemini_cached_contents (public_id, user_id, api_key_id, group_id, account_id, upstream_name, model,
 upstream_model, display_name, total_token_count, expire_time, channel_usage, route_fingerprint)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING id, created_at, updated_at`,
		record.PublicID, record.UserID, record.APIKeyID, record.GroupID, record.AccountID, record.UpstreamName,
		record.Model, record.UpstreamModel, record.DisplayName, record.TotalTokenCount, record.ExpireTime, channelUsage, record.RouteFingerprint)
	if err := row.Scan(&record.ID, &record.CreatedAt, &record.UpdatedAt); err != nil {
		return translatePersistenceError(err, nil, service.ErrGeminiCachedContentExists)
	}
	return nil
}

func (r *geminiCachedContentRepository) GetForOwner(ctx context.Context, apiKeyID int64, publicID string) (*service.GeminiCachedContent, error) {
	record, err := scanGeminiCachedContent(r.sql.QueryRowContext(ctx, `SELECT `+geminiCachedContentColumns+`
 FROM gemini_cached_contents
 WHERE public_id = $1 AND api_key_id = $2 AND deleted_at IS NULL`, publicID, apiKeyID))
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrGeminiCachedContentNotFound, nil)
	}
	return record, nil
}

func (r *geminiCachedContentRepository) ListForOwner(ctx context.Context, apiKeyID, groupID int64, activeAt time.Time, beforeID int64, limit int) ([]*service.GeminiCachedContent, error) {
	if limit <= 0 {
		limit = service.GeminiCachedContentListDefaultPageSize
	}
	rows, err := r.sql.QueryContext(ctx, `SELECT `+geminiCachedContentColumns+`
 FROM gemini_cached_contents
 WHERE api_key_id = $1 AND group_id = $2 AND deleted_at IS NULL AND expire_time > $3 AND ($4 <= 0 OR id < $4)
 ORDER BY id DESC
 LIMIT $5`, apiKeyID, groupID, activeAt, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.GeminiCachedContent
	for rows.Next() {
		record, err := scanGeminiCachedContent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (r *geminiCachedContentRepository) BeginMutation(ctx context.Context, id int64, baseline time.Time, token string, lease time.Duration) (bool, error) {
	result, err := r.sql.ExecContext(ctx, `UPDATE gemini_cached_contents
 SET mutation_token = $2, mutation_lease_until = NOW() + make_interval(secs => $3::double precision)
 WHERE id = $1 AND deleted_at IS NULL AND mutation_token IS NULL AND expire_time = $4`,
		id, token, lease.Seconds(), baseline)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected > 0 {
		return true, nil
	}
	var exists bool
	if err := r.sql.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM gemini_cached_contents WHERE id = $1 AND deleted_at IS NULL)`, id).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, service.ErrGeminiCachedContentNotFound
	}
	return false, nil
}

// The cache record owns the public ID and wallet identity. Only the eight
// character request suffix, never the mutation owner token, enters the lease ID.
const geminiBoundID = `'bound:'||c.api_key_id||':gcache:patch:'||c.public_id||':'||split_part(c.mutation_token,':',2)`

func (r *geminiCachedContentRepository) BeginFundedMutation(ctx context.Context, record *service.GeminiCachedContent, token string, lease time.Duration, amount float64) (*service.UsageKeyLimits, error) {
	db, ok := r.sql.(*sql.DB)
	parts := strings.Split(token, ":")
	if !ok || record == nil || !(amount > 0 && amount < 1e12) || amount != service.QuantizeUsageBillingAmount(amount) ||
		len(parts) != 3 || parts[0] != "bound" || len(parts[1]) != 8 || len(parts[2]) != 40 {
		return nil, service.ErrUsageBillingRequestConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Resolve stale claims before checking funds: the previous attempt may
	// still own the wallet's entire available balance.
	claimed, err := (&geminiCachedContentRepository{sql: tx}).BeginMutation(ctx, record.ID, record.ExpireTime, token, lease)
	if err != nil || !claimed {
		return nil, err
	}
	// A separate statement after the row lock observes the last wallet writer.
	var owner int64
	var limits service.UsageKeyLimits
	err = tx.QueryRowContext(ctx, `SELECT u.id, k.quota,k.rate_limit_5h,k.rate_limit_1d,k.rate_limit_7d
        FROM users u JOIN api_keys k ON k.user_id=u.id
        WHERE u.id=$1 AND k.id=$2 AND k.team_id IS NULL AND k.deleted_at IS NULL AND k.status='active'
          AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp())
          AND u.deleted_at IS NULL AND u.status='active' FOR UPDATE OF u FOR SHARE OF k`, record.UserID, record.APIKeyID).Scan(&owner, &limits.Quota, &limits.RateLimit5h, &limits.RateLimit1d, &limits.RateLimit7d)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrUsageBillingRequestConflict
	}
	if err != nil {
		return nil, err
	}
	var blocked, covered bool
	err = tx.QueryRowContext(ctx, personalSpendingFunds+`SELECT f.blocked, trunc(u.balance-f.pending,8)>=$2::numeric
        FROM users u CROSS JOIN funds f WHERE u.id=$1`, owner, amount).Scan(&blocked, &covered)
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, service.ErrBillingServiceUnavailable
	}
	if !covered {
		return nil, service.ErrInsufficientBalance
	}
	requestID := service.GeminiCachedContentUsageRequestIDPrefix + "patch:" + record.PublicID + ":" + parts[1]
	var id string
	err = tx.QueryRowContext(ctx, `INSERT INTO personal_transfer_leases(id,user_id,funding_state,reserved_amount)
        SELECT `+geminiBoundID+`,c.user_id,'bounded',$1 FROM gemini_cached_contents c
        WHERE c.id=$2 AND c.user_id=$3 AND c.api_key_id=$4 AND c.public_id=$5 AND c.account_id=$6 AND c.group_id=$7
          AND c.mutation_token=$8 AND c.mutation_lease_until>clock_timestamp()
          AND NOT EXISTS (SELECT 1 FROM usage_billing_events WHERE api_key_id=$4 AND request_id=$9
             UNION ALL SELECT 1 FROM usage_billing_dedup WHERE api_key_id=$4 AND request_id=$9
             UNION ALL SELECT 1 FROM usage_billing_dedup_archive WHERE api_key_id=$4 AND request_id=$9)
        RETURNING id`, amount, record.ID, owner, record.APIKeyID, record.PublicID, record.AccountID, record.GroupID, token, requestID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && id != "bound:"+strconv.FormatInt(record.APIKeyID, 10)+":"+requestID) {
		return nil, service.ErrUsageBillingRequestConflict
	}
	if err != nil {
		return nil, err
	}
	// Serialize competing extensions even with the Redis feature disabled.
	// Reject the excess claim here so it cannot block the earlier owner.
	if limits != (service.UsageKeyLimits{}) {
		if err := (&apiKeyRepository{sql: tx}).CheckCacheFundingQuota(ctx, record.APIKeyID, id, 0); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &limits, nil
}

func (r *geminiCachedContentRepository) TakeOverStaleMutation(ctx context.Context, id int64, token string, lease time.Duration) (*service.GeminiCachedContent, string, error) {
	var claimed string
	record, err := scanGeminiCachedContent(r.sql.QueryRowContext(ctx, `UPDATE gemini_cached_contents
 SET mutation_token = CASE WHEN mutation_token LIKE 'delete:%' THEN 'delete:' || $2
     WHEN mutation_token LIKE 'bound:%' THEN 'bound:'||split_part(mutation_token,':',2)||':'||$2 ELSE $2 END,
     mutation_lease_until = NOW() + make_interval(secs => $3::double precision)
 WHERE id = $1 AND deleted_at IS NULL AND mutation_token IS NOT NULL AND mutation_lease_until < NOW()
 RETURNING `+geminiCachedContentColumns+`, mutation_token`, id, token, lease.Seconds()), &claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return record, claimed, err
}

// Resolve the exact current owner's hold and its intent together. A recovery
// can only release; a positive extension must be staged with a matching bill.
func (r *geminiCachedContentRepository) finishMutation(ctx context.Context, id int64, token string, expiry *time.Time, forget bool) error {
	const finish = `UPDATE gemini_cached_contents c SET expire_time=COALESCE($3::timestamptz,expire_time),
        updated_at=CASE WHEN $4::boolean OR $3::timestamptz IS NOT NULL THEN NOW() ELSE updated_at END,
        deleted_at=CASE WHEN $4::boolean THEN NOW() ELSE deleted_at END, mutation_token=NULL,mutation_lease_until=NULL
        WHERE c.id=$1 AND c.mutation_token=$2 AND c.deleted_at IS NULL AND ($3::timestamptz IS NULL OR c.mutation_token NOT LIKE 'delete:%')`
	query := finish
	args := []any{id, token, expiry, forget}
	if strings.HasPrefix(token, "bound:") {
		const held = `WITH held AS (SELECT c.id,c.user_id,c.account_id,l.id AS lease_id,c.expire_time,l.reserved_amount
          FROM gemini_cached_contents c JOIN personal_transfer_leases l ON l.id=` + geminiBoundID + ` AND l.user_id=c.user_id
          WHERE c.id=$1 AND c.mutation_token=$2 AND c.deleted_at IS NULL AND l.funding_state='bounded'
          FOR UPDATE OF c,l), resolved AS (`
		if cmd := r.charge; cmd != nil {
			if expiry == nil || cmd.TeamID != nil || cmd.SubscriptionID != nil || cmd.SubscriptionCost != 0 || cmd.BillingType != service.BillingTypeBalance ||
				cmd.FundingLeaseID != "bound:"+strconv.FormatInt(cmd.APIKeyID, 10)+":"+cmd.RequestID {
				return service.ErrUsageBillingRequestConflict
			}
			query = held + `UPDATE personal_transfer_leases l SET reserved_amount=$5 FROM held h
              WHERE l.id=h.lease_id AND l.id=$6 AND h.reserved_amount>=$5 AND h.expire_time<$3
                AND h.user_id=$7 AND h.account_id=$8 RETURNING h.id) `
			args = append(args, cmd.BalanceCost, cmd.FundingLeaseID, cmd.UserID, cmd.AccountID)
		} else {
			query = held + `DELETE FROM personal_transfer_leases l USING held h
              WHERE l.id=h.lease_id AND ($3::timestamptz IS NULL OR h.expire_time>=$3) RETURNING h.id) `
		}
		query += finish + ` AND c.id IN (SELECT id FROM resolved)`
	}
	err := checkGeminiMutationResult(r.sql.ExecContext(ctx, query, args...))
	if expiry == nil && !forget && errors.Is(err, service.ErrGeminiCachedContentMutationConflict) {
		// Releasing an old owner is idempotent; a current owner whose hold
		// went missing or entered review must not report successful recovery.
		if strings.HasPrefix(token, "bound:") {
			var current bool
			if checkErr := r.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM gemini_cached_contents
				WHERE id=$1 AND mutation_token=$2 AND deleted_at IS NULL)`, id, token).Scan(&current); checkErr != nil {
				return checkErr
			}
			if current {
				return err
			}
		}
		return nil
	}
	return err
}

func (r *geminiCachedContentRepository) CommitMutation(ctx context.Context, id int64, token string, expireTime time.Time) error {
	return r.finishMutation(ctx, id, token, &expireTime, false)
}

func (r *geminiCachedContentRepository) ReleaseMutation(ctx context.Context, id int64, token string) error {
	return r.finishMutation(ctx, id, token, nil, false)
}

func (r *geminiCachedContentRepository) ListStaleMutations(ctx context.Context, limit int) ([]int64, error) {
	rows, err := r.sql.QueryContext(ctx, `SELECT id FROM gemini_cached_contents
 WHERE mutation_token IS NOT NULL AND deleted_at IS NULL AND mutation_lease_until < NOW()
 ORDER BY mutation_lease_until
 LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *geminiCachedContentRepository) DeleteMutation(ctx context.Context, id int64, token string) error {
	return r.finishMutation(ctx, id, token, nil, true)
}

func checkGeminiMutationResult(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrGeminiCachedContentMutationConflict
	}
	return nil
}

type geminiCachedContentScanner interface {
	Scan(dest ...any) error
}

func scanGeminiCachedContent(row geminiCachedContentScanner, extra ...any) (*service.GeminiCachedContent, error) {
	var record service.GeminiCachedContent
	var channelUsage []byte
	dest := []any{
		&record.ID,
		&record.PublicID,
		&record.UserID,
		&record.APIKeyID,
		&record.GroupID,
		&record.AccountID,
		&record.UpstreamName,
		&record.Model,
		&record.UpstreamModel,
		&record.DisplayName,
		&record.TotalTokenCount,
		&record.ExpireTime,
		&channelUsage,
		&record.CreatedAt,
		&record.UpdatedAt,
		&record.RouteFingerprint,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	if len(channelUsage) > 0 {
		if err := json.Unmarshal(channelUsage, &record.ChannelUsage); err != nil {
			return nil, err
		}
	}
	return &record, nil
}
