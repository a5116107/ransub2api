package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitor"
	"github.com/Wei-Shaw/sub2api/ent/channelmonitorhistory"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
)

// channelMonitorRepository 实现 service.ChannelMonitorRepository。
//
// 选型说明：
//   - CRUD 走 ent，复用项目的事务上下文支持
//   - 聚合查询（latest per model / availability）走原生 SQL，避免 ent 在 GROUP BY 上
//     的样板代码，并保证索引能被命中
type channelMonitorRepository struct {
	client *dbent.Client
	db     *sql.DB
}

// NewChannelMonitorRepository 创建仓储实例。
func NewChannelMonitorRepository(client *dbent.Client, db *sql.DB) service.ChannelMonitorRepository {
	return &channelMonitorRepository{client: client, db: db}
}

// ---------- CRUD ----------

func (r *channelMonitorRepository) Create(ctx context.Context, m *service.ChannelMonitor) error {
	var created *dbent.ChannelMonitor
	err := withMonitoringCoverageWrite(ctx, clientFromContext(ctx, r.client), func(client *dbent.Client) error {
		builder := client.ChannelMonitor.Create().
			SetName(m.Name).
			SetProvider(channelmonitor.Provider(m.Provider)).
			SetAPIMode(defaultAPIModeRepo(m.APIMode)).
			SetEndpoint(m.Endpoint).
			SetAPIKeyEncrypted(m.APIKey). // 调用方传入的已是密文
			SetPrimaryModel(m.PrimaryModel).
			SetExtraModels(emptySliceIfNil(m.ExtraModels)).
			SetGroupName(m.GroupName).
			SetEnabled(m.Enabled).
			SetIntervalSeconds(m.IntervalSeconds).
			SetJitterSeconds(m.JitterSeconds).
			SetCreatedBy(m.CreatedBy).
			SetExtraHeaders(channelMonitorHeadersForPersistence(m)).
			SetBodyOverrideMode(defaultBodyModeRepo(m.BodyOverrideMode)).
			SetCheckMode(defaultCheckModeRepo(m.CheckMode))
		if m.TemplateID != nil {
			builder = builder.SetTemplateID(*m.TemplateID)
		}
		if m.AccountID != nil {
			builder = builder.SetAccountID(*m.AccountID)
		}
		if m.BodyOverride != nil {
			builder = builder.SetBodyOverride(m.BodyOverride)
		}

		var err error
		created, err = builder.Save(ctx)
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}, func(ctx context.Context, tx sqlQueryer) error {
		return validateMonitoringCoverageActiveWrite(ctx, tx, m.Enabled)
	})
	if err != nil {
		return err
	}
	m.ID = created.ID
	m.CreatedAt = created.CreatedAt
	m.UpdatedAt = created.UpdatedAt
	return nil
}

// Observation-only CAS. Hold the same short lock as coverage configuration,
// but never reject publishing evidence that reveals an existing shortfall.
// It does not update cadence, credentials, checked_at or user-visible timestamps.
func (r *channelMonitorRepository) RecordBudgetCredentialScope(ctx context.Context, expected *service.ChannelMonitor) (bool, error) {
	if expected == nil || expected.ID <= 0 {
		return false, nil
	}
	value := ""
	if expected.BudgetCredentialScope != nil {
		if len(service.ValidatedChannelMonitorBudgetCredentials(expected)) == 0 {
			return false, nil
		}
		raw, err := json.Marshal(expected.BudgetCredentialScope)
		if err != nil {
			return false, err
		}
		value = string(raw)
	}
	headers := make(map[string]string, len(expected.ExtraHeaders))
	for key, val := range expected.ExtraHeaders {
		if key != service.ChannelMonitorBudgetCredentialScopeMetadataKey && key != service.ChannelMonitorDuplicateOperationIDMetadataKey {
			headers[key] = val
		}
	}
	rawHeaders, err := json.Marshal(headers)
	if err != nil {
		return false, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, monitoringProbeBudgetLockID); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE channel_monitors SET extra_headers=CASE WHEN $1='' THEN extra_headers-$2
 ELSE jsonb_set(COALESCE(extra_headers,'{}'::jsonb),ARRAY[$2],to_jsonb($1::text)) END
 WHERE id=$3 AND provider=$4 AND COALESCE(NULLIF(api_mode,''),'chat_completions')=$5 AND api_key_encrypted=$6
 AND COALESCE(NULLIF(check_mode,''),'probe')=$7
 AND (COALESCE(extra_headers,'{}'::jsonb)-$2-$8)=$9::jsonb
 AND COALESCE(extra_headers->>$2,'') IS DISTINCT FROM $1`, value, service.ChannelMonitorBudgetCredentialScopeMetadataKey,
		expected.ID, expected.Provider, defaultAPIModeRepo(expected.APIMode), expected.APIKey, defaultCheckModeRepo(expected.CheckMode),
		service.ChannelMonitorDuplicateOperationIDMetadataKey, string(rawHeaders))
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, tx.Commit()
}

func (r *channelMonitorRepository) FindByDuplicateOperationID(ctx context.Context, operationID string) (*service.ChannelMonitor, error) {
	if strings.TrimSpace(operationID) == "" {
		return nil, nil
	}
	client := clientFromContext(ctx, r.client)
	row, err := client.ChannelMonitor.Query().
		Where(func(selector *entsql.Selector) {
			selector.Where(sqljson.ValueEQ(
				channelmonitor.FieldExtraHeaders,
				operationID,
				sqljson.Path(service.ChannelMonitorDuplicateOperationIDMetadataKey),
			))
		}).
		Order(dbent.Asc(channelmonitor.FieldID)).
		First(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find channel monitor duplicate operation: %w", err)
	}
	return entToServiceMonitor(row), nil
}

func (r *channelMonitorRepository) GetByID(ctx context.Context, id int64) (*service.ChannelMonitor, error) {
	// Read the row and its configuration identity from one MVCC snapshot.
	// updated_at alone does not cover FK or direct configuration writes.
	var raw []byte
	var configurationKey string
	var createdAt, updatedAt time.Time
	var checkedAt sql.NullTime
	err := scanSingleRow(ctx, r.client, `SELECT to_jsonb(m)-'created_at'-'updated_at'-'last_checked_at',`+channelMonitorConfigurationKeySQL+`,
 m.created_at,m.updated_at,m.last_checked_at FROM channel_monitors m WHERE m.id=$1`, []any{id},
		&raw, &configurationKey, &createdAt, &updatedAt, &checkedAt)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	// Ent deliberately excludes ciphertext from its JSON representation. Decode
	// that one private column explicitly; conversion still uses the same adapter.
	var stored struct {
		dbent.ChannelMonitor
		EncryptedKey string `json:"api_key_encrypted"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("decode channel monitor snapshot: %w", err)
	}
	stored.APIKeyEncrypted = stored.EncryptedKey
	// Keep the driver's existing timezone/precision representation. JSON would
	// otherwise replace time.UTC with an anonymous zero-offset Location.
	stored.CreatedAt, stored.UpdatedAt = createdAt, updatedAt
	if checkedAt.Valid {
		stored.LastCheckedAt = &checkedAt.Time
	}
	m := entToServiceMonitor(&stored.ChannelMonitor)
	m.ScheduledConfigurationKey = configurationKey
	return m, nil
}

func (r *channelMonitorRepository) Update(ctx context.Context, m *service.ChannelMonitor) error {
	var updated *dbent.ChannelMonitor
	err := withMonitoringCoverageWrite(ctx, clientFromContext(ctx, r.client), func(client *dbent.Client) error {
		updater := client.ChannelMonitor.UpdateOneID(m.ID).
			SetName(m.Name).
			SetProvider(channelmonitor.Provider(m.Provider)).
			SetAPIMode(defaultAPIModeRepo(m.APIMode)).
			SetEndpoint(m.Endpoint).
			SetAPIKeyEncrypted(m.APIKey).
			SetPrimaryModel(m.PrimaryModel).
			SetExtraModels(emptySliceIfNil(m.ExtraModels)).
			SetGroupName(m.GroupName).
			SetEnabled(m.Enabled).
			SetIntervalSeconds(m.IntervalSeconds).
			SetJitterSeconds(m.JitterSeconds).
			SetExtraHeaders(channelMonitorHeadersForPersistence(m)).
			SetBodyOverrideMode(defaultBodyModeRepo(m.BodyOverrideMode)).
			SetCheckMode(defaultCheckModeRepo(m.CheckMode))
		if m.TemplateID != nil {
			updater = updater.SetTemplateID(*m.TemplateID)
		} else {
			updater = updater.ClearTemplateID()
		}
		if m.AccountID != nil {
			updater = updater.SetAccountID(*m.AccountID)
		} else {
			updater = updater.ClearAccountID()
		}
		if m.BodyOverride != nil {
			updater = updater.SetBodyOverride(m.BodyOverride)
		} else {
			updater = updater.ClearBodyOverride()
		}

		var err error
		updated, err = updater.Save(ctx)
		if err != nil {
			return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
		}
		// The configuration trigger advances the generation in this transaction,
		// preserving its revision while fencing identical and A-to-B-to-A saves.
		return nil
	}, func(ctx context.Context, tx sqlQueryer) error {
		return validateMonitoringCoverageActiveWrite(ctx, tx, m.Enabled)
	})
	if err != nil {
		return err
	}
	m.UpdatedAt = updated.UpdatedAt
	return nil
}

func (r *channelMonitorRepository) Delete(ctx context.Context, id int64) error {
	client := clientFromContext(ctx, r.client)
	if err := client.ChannelMonitor.DeleteOneID(id).Exec(ctx); err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	return nil
}

func (r *channelMonitorRepository) List(ctx context.Context, params service.ChannelMonitorListParams) ([]*service.ChannelMonitor, int64, error) {
	q := r.client.ChannelMonitor.Query()
	if params.Provider != "" {
		q = q.Where(channelmonitor.ProviderEQ(channelmonitor.Provider(params.Provider)))
	}
	if params.Enabled != nil {
		q = q.Where(channelmonitor.EnabledEQ(*params.Enabled))
	}
	if s := strings.TrimSpace(params.Search); s != "" {
		q = q.Where(channelmonitor.Or(
			channelmonitor.NameContainsFold(s),
			channelmonitor.GroupNameContainsFold(s),
			channelmonitor.PrimaryModelContainsFold(s),
		))
	}

	total, err := q.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count monitors: %w", err)
	}

	pageSize := params.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	page := params.Page
	if page <= 0 {
		page = 1
	}

	rows, err := q.
		Order(dbent.Desc(channelmonitor.FieldID)).
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list monitors: %w", err)
	}

	out := make([]*service.ChannelMonitor, 0, len(rows))
	for _, row := range rows {
		out = append(out, entToServiceMonitor(row))
	}
	return out, int64(total), nil
}

// ---------- 调度器辅助 ----------

func (r *channelMonitorRepository) ListEnabled(ctx context.Context) ([]*service.ChannelMonitor, error) {
	rows, err := r.client.ChannelMonitor.Query().
		Where(channelmonitor.EnabledEQ(true)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list enabled monitors: %w", err)
	}
	out := make([]*service.ChannelMonitor, 0, len(rows))
	for _, row := range rows {
		out = append(out, entToServiceMonitor(row))
	}
	return out, nil
}

// LoadScheduleSnapshot avoids loading credentials when nothing changed. After
// a change, the clock, enabled rows and their generations share one SQL snapshot.
func (r *channelMonitorRepository) LoadScheduleSnapshot(ctx context.Context, known int64) (*service.ChannelMonitorScheduleSnapshot, error) {
	var revision int64
	if err := r.db.QueryRowContext(ctx, `SELECT revision FROM channel_monitor_schedule_clock WHERE id=1`).Scan(&revision); err != nil {
		return nil, fmt.Errorf("read channel monitor schedule revision: %w", err)
	}
	if revision == known {
		return nil, nil
	}
	tx, err := r.client.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := scanSingleRow(ctx, tx.Client(), `SELECT revision FROM channel_monitor_schedule_clock WHERE id=1`, nil, &revision); err != nil {
		return nil, err
	}
	rows, err := tx.ChannelMonitor.Query().Where(channelmonitor.EnabledEQ(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	snapshot := &service.ChannelMonitorScheduleSnapshot{Revision: revision, Monitors: make([]*service.ChannelMonitor, 0, len(rows)),
		Revisions: make(map[int64]int64, len(rows))}
	for _, row := range rows {
		snapshot.Monitors = append(snapshot.Monitors, entToServiceMonitor(row))
	}
	result, err := tx.Client().QueryContext(ctx, `SELECT c.monitor_id,c.schedule_revision FROM channel_monitor_probe_claims c
 JOIN channel_monitors m ON m.id=c.monitor_id WHERE m.enabled`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = result.Close() }()
	for result.Next() {
		var id, generation int64
		if err := result.Scan(&id, &generation); err != nil {
			return nil, err
		}
		snapshot.Revisions[id] = generation
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	if err := result.Close(); err != nil {
		return nil, err
	}
	for _, m := range snapshot.Monitors {
		if _, ok := snapshot.Revisions[m.ID]; !ok {
			return nil, fmt.Errorf("channel monitor schedule generation missing for monitor %d", m.ID)
		}
	}
	return snapshot, tx.Commit()
}

func (r *channelMonitorRepository) MarkChecked(ctx context.Context, id int64, checkedAt time.Time) error {
	client := clientFromContext(ctx, r.client)
	if err := client.ChannelMonitor.UpdateOneID(id).
		SetLastCheckedAt(checkedAt).
		Exec(ctx); err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}
	return nil
}

// Configuration identities exclude observation writes and include future stored
// fields. Compute them from the row, never a decrypted/normalized projection,
// without persisting another credential copy.
const channelMonitorConfigurationKeySQL = `md5(((to_jsonb(m)-'last_checked_at'-'updated_at') ||
 jsonb_build_object('extra_headers',COALESCE(m.extra_headers,'{}'::jsonb)
 -'sub2api:budget_credential_scope'-'sub2api:duplicate_operation_id'))::text)`

func (r *channelMonitorRepository) ClaimScheduledCheck(ctx context.Context, expected *service.ChannelMonitor, ttl, delay time.Duration) (*service.ChannelMonitorScheduledClaim, error) {
	if expected == nil || expected.ID <= 0 || len(expected.ScheduledConfigurationKey) != 32 || ttl <= 0 || delay <= 0 {
		return nil, fmt.Errorf("invalid channel monitor scheduled claim")
	}
	claim := &service.ChannelMonitorScheduledClaim{ID: uuid.NewString()}
	var remaining float64
	var due, review sql.NullTime
	// Lock the monitor before its previous claim, as configuration/finish do.
	// Read the locked previous row before advancing its schedule; a restart or
	// competing claimant must not substitute its worker start time for this age.
	err := r.db.QueryRowContext(ctx, `WITH current_monitor AS MATERIALIZED (
 SELECT m.* FROM channel_monitors m WHERE m.id=$1 AND m.enabled AND m.updated_at=$5
 AND `+channelMonitorConfigurationKeySQL+`=$6 FOR NO KEY UPDATE
 ), previous AS MATERIALIZED (
 SELECT c.* FROM channel_monitor_probe_claims c JOIN current_monitor m ON m.id=c.monitor_id
 FOR NO KEY UPDATE OF c
 ), saved AS (
 INSERT INTO channel_monitor_probe_claims AS c
 (monitor_id,configuration_key,lease_id,lease_expires_at,next_due_at)
 SELECT COALESCE(p.monitor_id,m.id),`+channelMonitorConfigurationKeySQL+`,$2::uuid,
 clock_timestamp()+$3*interval '1 second',clock_timestamp()+$4*interval '1 second'
 FROM current_monitor m LEFT JOIN previous p ON p.monitor_id=m.id
 ON CONFLICT(monitor_id) DO UPDATE SET configuration_key=EXCLUDED.configuration_key,
 lease_id=EXCLUDED.lease_id,lease_expires_at=EXCLUDED.lease_expires_at,next_due_at=EXCLUDED.next_due_at
 WHERE c.configuration_key<>EXCLUDED.configuration_key OR
 (c.lease_id IS NOT NULL AND c.lease_expires_at<=clock_timestamp()) OR
 (c.lease_id IS NULL AND c.next_due_at<=clock_timestamp())
 RETURNING monitor_id,configuration_key,next_due_at
 ) SELECT s.configuration_key,EXTRACT(EPOCH FROM s.next_due_at-clock_timestamp()),
 CASE WHEN p.configuration_key=s.configuration_key AND isfinite(p.next_due_at)
 THEN CASE WHEN p.lease_id IS NOT NULL AND isfinite(p.lease_expires_at) AND p.lease_expires_at<=clock_timestamp()
 THEN LEAST(p.next_due_at,p.lease_expires_at) ELSE p.next_due_at END END,
 CASE WHEN p.configuration_key=s.configuration_key AND p.last_observation_revision=p.schedule_revision
 AND isfinite(p.next_due_at) AND p.next_due_at<=clock_timestamp() THEN p.next_due_at END
 FROM saved s LEFT JOIN previous p ON p.monitor_id=s.monitor_id`, expected.ID, claim.ID, ttl.Seconds(), delay.Seconds(), expected.UpdatedAt, expected.ScheduledConfigurationKey).
		Scan(&claim.ConfigurationKey, &remaining, &due, &review)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.db.QueryRowContext(ctx, `SELECT GREATEST(0,EXTRACT(EPOCH FROM
 CASE WHEN c.lease_id IS NOT NULL AND c.lease_expires_at>clock_timestamp()
 THEN CASE WHEN c.next_due_at>clock_timestamp() THEN LEAST(c.next_due_at,c.lease_expires_at) ELSE c.lease_expires_at END
 ELSE c.next_due_at END-clock_timestamp())) FROM channel_monitor_probe_claims c JOIN channel_monitors m ON m.id=c.monitor_id
 WHERE m.id=$1 AND m.enabled AND m.updated_at=$2 AND c.configuration_key=$3
 AND c.configuration_key=`+channelMonitorConfigurationKeySQL, expected.ID, expected.UpdatedAt, expected.ScheduledConfigurationKey).Scan(&remaining)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		after := time.Duration(remaining * float64(time.Second))
		if after < time.Millisecond {
			after = time.Millisecond
		}
		return nil, &service.ChannelMonitorScheduledWait{After: after}
	}
	if err != nil {
		return nil, err
	}
	claim.NextDelay = time.Duration(remaining * float64(time.Second))
	if claim.NextDelay < 0 {
		claim.NextDelay = 0
	}
	if due.Valid {
		claim.Order.DueAt = due.Time.UTC()
	}
	if review.Valid {
		claim.Order.ReviewAt = review.Time.UTC()
	}
	return claim, nil
}

func (r *channelMonitorRepository) RenewScheduledCheck(ctx context.Context, id int64, claim *service.ChannelMonitorScheduledClaim, ttl time.Duration) (bool, error) {
	if claim == nil || ttl <= 0 {
		return false, fmt.Errorf("invalid channel monitor scheduled renewal")
	}
	result, err := r.db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims c
 SET lease_expires_at=clock_timestamp()+$4*interval '1 second' FROM channel_monitors m
 WHERE c.monitor_id=$1 AND m.id=c.monitor_id AND m.enabled AND c.lease_id=$2::uuid
 AND c.configuration_key=$3 AND c.lease_expires_at>clock_timestamp()
 AND c.configuration_key=`+channelMonitorConfigurationKeySQL, id, claim.ID, claim.ConfigurationKey, ttl.Seconds())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

func (r *channelMonitorRepository) FinishScheduledCheck(ctx context.Context, id int64, claim *service.ChannelMonitorScheduledClaim, rows []*service.ChannelMonitorHistoryRow) (bool, error) {
	if claim == nil {
		return false, fmt.Errorf("missing channel monitor scheduled claim")
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var checkedAt time.Time
	// Acquire the monitor before its claim, matching claim/configuration writes.
	// A joining FOR UPDATE can lock the claim first and deadlock a contender.
	err = scanSingleRow(ctx, tx.Client(), `WITH current_monitor AS MATERIALIZED (
 SELECT m.* FROM channel_monitors m WHERE m.id=$1 AND m.enabled FOR NO KEY UPDATE
 ) SELECT clock_timestamp() FROM current_monitor m
 JOIN channel_monitor_probe_claims c ON m.id=c.monitor_id WHERE c.monitor_id=$1
 AND c.lease_id=$2::uuid AND c.configuration_key=$3 AND c.lease_expires_at>clock_timestamp()
 AND c.configuration_key=`+channelMonitorConfigurationKeySQL+` FOR NO KEY UPDATE OF c`,
		[]any{id, claim.ID, claim.ConfigurationKey}, &checkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row == nil || row.MonitorID != id {
			return false, fmt.Errorf("channel monitor history does not belong to scheduled claim")
		}
	}
	txCtx := dbent.NewTxContext(ctx, tx)
	if err := r.InsertHistoryBatch(txCtx, rows); err != nil {
		return false, err
	}
	if len(rows) > 0 {
		if err := r.MarkChecked(txCtx, id, checkedAt); err != nil {
			return false, err
		}
	}
	result, err := tx.Client().ExecContext(ctx, `UPDATE channel_monitor_probe_claims
 SET lease_id=NULL,lease_expires_at=NULL,
 last_observation_revision=CASE WHEN $3 THEN schedule_revision ELSE last_observation_revision END
 WHERE monitor_id=$1 AND lease_id=$2::uuid
 AND lease_expires_at>clock_timestamp()`, id, claim.ID, len(rows) > 0)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return false, err
	}
	return true, tx.Commit()
}

func (r *channelMonitorRepository) ReleaseScheduledCheck(ctx context.Context, id int64, claim *service.ChannelMonitorScheduledClaim, retry bool) error {
	if claim == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE channel_monitor_probe_claims
 SET lease_id=NULL,lease_expires_at=NULL,next_due_at=CASE WHEN $3 THEN clock_timestamp() ELSE next_due_at END
 WHERE monitor_id=$1 AND lease_id=$2::uuid`, id, claim.ID, retry)
	return err
}

func (r *channelMonitorRepository) InsertHistoryBatch(ctx context.Context, rows []*service.ChannelMonitorHistoryRow) error {
	if len(rows) == 0 {
		return nil
	}
	client := clientFromContext(ctx, r.client)
	bulk := make([]*dbent.ChannelMonitorHistoryCreate, 0, len(rows))
	for _, row := range rows {
		c := client.ChannelMonitorHistory.Create().
			SetMonitorID(row.MonitorID).
			SetModel(row.Model).
			SetStatus(channelmonitorhistory.Status(row.Status)).
			SetMessage(row.Message).
			SetCheckedAt(row.CheckedAt)
		if row.LatencyMs != nil {
			c = c.SetLatencyMs(*row.LatencyMs)
		}
		if row.PingLatencyMs != nil {
			c = c.SetPingLatencyMs(*row.PingLatencyMs)
		}
		if row.Quota != nil {
			c = c.SetQuota(row.Quota)
		}
		bulk = append(bulk, c)
	}
	if _, err := client.ChannelMonitorHistory.CreateBulk(bulk...).Save(ctx); err != nil {
		return fmt.Errorf("insert history bulk: %w", err)
	}
	return nil
}

// DeleteHistoryBefore 物理删 checked_at < before 的明细，分批 channelMonitorPruneBatchSize 行一批，
// 避免单事务删除过多引起锁/WAL 压力。借助 (checked_at) 索引定位小批 id，再按 id 删。
func (r *channelMonitorRepository) DeleteHistoryBefore(ctx context.Context, before time.Time) (int64, error) {
	return deleteChannelMonitorBatched(ctx, r.db, channelMonitorPruneHistorySQL, before)
}

// ListHistory 按 checked_at 倒序返回某个监控的最近 N 条历史记录。
// model 为空时不过滤；非空时只返回该模型的记录。
func (r *channelMonitorRepository) ListHistory(ctx context.Context, monitorID int64, model string, limit int) ([]*service.ChannelMonitorHistoryEntry, error) {
	q := r.client.ChannelMonitorHistory.Query().
		Where(channelmonitorhistory.MonitorIDEQ(monitorID))
	if strings.TrimSpace(model) != "" {
		q = q.Where(channelmonitorhistory.ModelEQ(model))
	}
	rows, err := q.
		Order(dbent.Desc(channelmonitorhistory.FieldCheckedAt)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list history: %w", err)
	}
	out := make([]*service.ChannelMonitorHistoryEntry, 0, len(rows))
	for _, row := range rows {
		entry := &service.ChannelMonitorHistoryEntry{
			ID:            row.ID,
			Model:         row.Model,
			Status:        string(row.Status),
			LatencyMs:     row.LatencyMs,
			PingLatencyMs: row.PingLatencyMs,
			Message:       row.Message,
			CheckedAt:     row.CheckedAt,
			Quota:         row.Quota,
		}
		out = append(out, entry)
	}
	return out, nil
}

// ---------- 用户视图聚合（原生 SQL） ----------

// ListLatestPerModel 用 DISTINCT ON 取每个 (monitor_id, model) 的最近一条记录。
// 借助 (monitor_id, model, checked_at DESC) 索引可走 Index Scan。
func (r *channelMonitorRepository) ListLatestPerModel(ctx context.Context, monitorID int64) ([]*service.ChannelMonitorLatest, error) {
	const q = `
		SELECT DISTINCT ON (model)
		    model, status, latency_ms, ping_latency_ms, checked_at
		FROM channel_monitor_histories
		WHERE monitor_id = $1
		ORDER BY model, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, monitorID)
	if err != nil {
		return nil, fmt.Errorf("query latest per model: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*service.ChannelMonitorLatest, 0)
	for rows.Next() {
		l := &service.ChannelMonitorLatest{}
		var latency, ping sql.NullInt64
		if err := rows.Scan(&l.Model, &l.Status, &latency, &ping, &l.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan latest row: %w", err)
		}
		assignNullInt(&l.LatencyMs, latency)
		assignNullInt(&l.PingLatencyMs, ping)
		out = append(out, l)
	}
	return out, rows.Err()
}

// assignNullInt 把 sql.NullInt64 解包到 *int 指针目标（valid 才分配新 int）。
// 集中实现避免 latency / ping 两处重复 if latency.Valid { v := int(...) ... } 模板。
func assignNullInt(dst **int, n sql.NullInt64) {
	if !n.Valid {
		return
	}
	v := int(n.Int64)
	*dst = &v
}

// scanMonitorQuota 把裸 SQL 读出的 JSONB quota 列解包为配额快照。
// NULL（探活模式旧行）返回 nil；解析失败也返回 nil 并由调用方日志感知，
// 不阻断列表渲染（与聚合层"失败仅日志"的原则一致）。
func scanMonitorQuota(data []byte) *domain.MonitorQuotaSnapshot {
	if len(data) == 0 {
		return nil
	}
	snapshot := &domain.MonitorQuotaSnapshot{}
	if err := json.Unmarshal(data, snapshot); err != nil {
		return nil
	}
	return snapshot
}

// ComputeAvailability 计算指定窗口内每个模型的可用率与平均延迟。
// "可用" = status IN (operational, degraded)。
//
// 数据来源：明细表只保留 1 天；窗口前其余天数走聚合表。
// 明细保留 30 天（monitorHistoryRetentionDays），窗口 <= 30 天时直接扫 histories，
// 精度到秒，避免与聚合表 UNION 带来的 UTC 日切精度损失。
func (r *channelMonitorRepository) ComputeAvailability(ctx context.Context, monitorID int64, windowDays int) ([]*service.ChannelMonitorAvailability, error) {
	if windowDays <= 0 {
		windowDays = 7
	}
	const q = `
		SELECT model,
		       COUNT(*)                                                             AS total,
		       COUNT(*) FILTER (WHERE status IN ('operational','degraded'))         AS ok,
		       CASE WHEN COUNT(latency_ms) > 0
		            THEN SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL)::float8 / COUNT(latency_ms)
		            ELSE NULL END                                                   AS avg_latency_ms
		FROM channel_monitor_histories
		WHERE monitor_id = $1
		  AND checked_at >= NOW() - ($2::int || ' days')::interval
		GROUP BY model
	`
	rows, err := r.db.QueryContext(ctx, q, monitorID, windowDays)
	if err != nil {
		return nil, fmt.Errorf("query availability: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*service.ChannelMonitorAvailability, 0)
	for rows.Next() {
		row, err := scanAvailabilityRow(rows, windowDays)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// scanAvailabilityRow 把单行 (model, total, ok, avg_latency) 扫描为 ChannelMonitorAvailability。
// 仅服务于 ComputeAvailability（4 列）；批量版本因为多一列 monitor_id 直接 inline 调 finalizeAvailabilityRow。
func scanAvailabilityRow(rows interface{ Scan(...any) error }, windowDays int) (*service.ChannelMonitorAvailability, error) {
	row := &service.ChannelMonitorAvailability{WindowDays: windowDays}
	var avgLatency sql.NullFloat64
	if err := rows.Scan(&row.Model, &row.TotalChecks, &row.OperationalChecks, &avgLatency); err != nil {
		return nil, fmt.Errorf("scan availability row: %w", err)
	}
	finalizeAvailabilityRow(row, avgLatency)
	return row, nil
}

// finalizeAvailabilityRow 根据 OperationalChecks/TotalChecks 算出可用率，
// 并把 sql.NullFloat64 的平均延迟解包为 *int。两处复用避免维护漂移。
func finalizeAvailabilityRow(row *service.ChannelMonitorAvailability, avgLatency sql.NullFloat64) {
	if row.TotalChecks > 0 {
		row.AvailabilityPct = float64(row.OperationalChecks) * 100.0 / float64(row.TotalChecks)
	}
	if avgLatency.Valid {
		v := int(avgLatency.Float64)
		row.AvgLatencyMs = &v
	}
}

// ListLatestForMonitorIDs 一次性查询多个监控的"每个 (monitor_id, model) 最近一条"记录。
// 利用 PG 的 DISTINCT ON 特性，借助 (monitor_id, model, checked_at DESC) 索引可走 Index Scan。
func (r *channelMonitorRepository) ListLatestForMonitorIDs(ctx context.Context, ids []int64) (map[int64][]*service.ChannelMonitorLatest, error) {
	out := make(map[int64][]*service.ChannelMonitorLatest, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const q = `
		SELECT DISTINCT ON (monitor_id, model)
		    monitor_id, model, status, latency_ms, ping_latency_ms, checked_at, quota
		FROM channel_monitor_histories
		WHERE monitor_id = ANY($1)
		ORDER BY monitor_id, model, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("query latest batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		l := &service.ChannelMonitorLatest{}
		var latency, ping sql.NullInt64
		var quota []byte
		if err := rows.Scan(&monitorID, &l.Model, &l.Status, &latency, &ping, &l.CheckedAt, &quota); err != nil {
			return nil, fmt.Errorf("scan latest batch row: %w", err)
		}
		assignNullInt(&l.LatencyMs, latency)
		assignNullInt(&l.PingLatencyMs, ping)
		l.Quota = scanMonitorQuota(quota)
		out[monitorID] = append(out[monitorID], l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRecentHistoryForMonitors 为多个 monitor 批量取各自"指定模型"最近 N 条历史（按 checked_at DESC，最新在前）。
// primaryModels[monitorID] 指定该监控要过滤的模型名；monitor 不在 primaryModels 中的记录不返回。
// 通过 CTE + unnest(两个 int8/text 数组) 构造 (monitor_id, model) 白名单，
// 再用 ROW_NUMBER() OVER (PARTITION BY monitor_id) 取各自前 N 条。
//
// 返回值：map[monitorID] -> []*ChannelMonitorHistoryEntry（不含 message，减少网络开销）。
// 空 ids / 空 primaryModels 返回空 map，不报错。
func (r *channelMonitorRepository) ListRecentHistoryForMonitors(
	ctx context.Context,
	ids []int64,
	primaryModels map[int64]string,
	perMonitorLimit int,
) (map[int64][]*service.ChannelMonitorHistoryEntry, error) {
	out := make(map[int64][]*service.ChannelMonitorHistoryEntry, len(ids))
	pairIDs, pairModels := buildMonitorModelPairs(ids, primaryModels)
	if len(pairIDs) == 0 {
		return out, nil
	}
	perMonitorLimit = clampTimelineLimit(perMonitorLimit)

	const q = `
		WITH targets AS (
		    SELECT unnest($1::bigint[]) AS monitor_id,
		           unnest($2::text[])   AS model
		),
		ranked AS (
		    SELECT h.monitor_id,
		           h.status,
		           h.latency_ms,
		           h.ping_latency_ms,
		           h.checked_at,
		           ROW_NUMBER() OVER (PARTITION BY h.monitor_id ORDER BY h.checked_at DESC) AS rn
		    FROM channel_monitor_histories h
		    JOIN targets t
		      ON t.monitor_id = h.monitor_id AND t.model = h.model
		)
		SELECT monitor_id, status, latency_ms, ping_latency_ms, checked_at
		FROM ranked
		WHERE rn <= $3
		ORDER BY monitor_id, checked_at DESC
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(pairIDs), pq.Array(pairModels), perMonitorLimit)
	if err != nil {
		return nil, fmt.Errorf("query recent history batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		entry := &service.ChannelMonitorHistoryEntry{}
		var latency, ping sql.NullInt64
		if err := rows.Scan(&monitorID, &entry.Status, &latency, &ping, &entry.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan recent history row: %w", err)
		}
		assignNullInt(&entry.LatencyMs, latency)
		assignNullInt(&entry.PingLatencyMs, ping)
		out[monitorID] = append(out[monitorID], entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// buildMonitorModelPairs 基于 ids 过滤出有效的 (monitor_id, model) 对，model 为空时跳过。
// 保证两个数组长度一致且一一对应，供 unnest 展开。
func buildMonitorModelPairs(ids []int64, primaryModels map[int64]string) ([]int64, []string) {
	if len(ids) == 0 || len(primaryModels) == 0 {
		return nil, nil
	}
	pairIDs := make([]int64, 0, len(ids))
	pairModels := make([]string, 0, len(ids))
	for _, id := range ids {
		model, ok := primaryModels[id]
		if !ok || strings.TrimSpace(model) == "" {
			continue
		}
		pairIDs = append(pairIDs, id)
		pairModels = append(pairModels, model)
	}
	return pairIDs, pairModels
}

// timelineLimit* 批量 timeline 查询的 perMonitorLimit 夹紧范围。
// 下限 1 表示至少返回最近一条；上限 200 控制单次响应体与 SQL 内存占用（ROW_NUMBER 窗口上限）。
const (
	timelineLimitMin = 1
	timelineLimitMax = 200
)

// clampTimelineLimit 把 perMonitorLimit 夹紧到 [timelineLimitMin, timelineLimitMax]，避免非法值或超大查询。
func clampTimelineLimit(n int) int {
	if n < timelineLimitMin {
		return timelineLimitMin
	}
	if n > timelineLimitMax {
		return timelineLimitMax
	}
	return n
}

// ComputeAvailabilityForMonitors 一次性计算多个监控在某个窗口内的每模型可用率与平均延迟。
// 明细保留 30 天，直接扫 histories（窗口 <= 30 天时无需聚合）。
func (r *channelMonitorRepository) ComputeAvailabilityForMonitors(ctx context.Context, ids []int64, windowDays int) (map[int64][]*service.ChannelMonitorAvailability, error) {
	out := make(map[int64][]*service.ChannelMonitorAvailability, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	if windowDays <= 0 {
		windowDays = 7
	}
	const q = `
		SELECT monitor_id,
		       model,
		       COUNT(*)                                                             AS total,
		       COUNT(*) FILTER (WHERE status IN ('operational','degraded'))         AS ok,
		       CASE WHEN COUNT(latency_ms) > 0
		            THEN SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL)::float8 / COUNT(latency_ms)
		            ELSE NULL END                                                   AS avg_latency_ms
		FROM channel_monitor_histories
		WHERE monitor_id = ANY($1)
		  AND checked_at >= NOW() - ($2::int || ' days')::interval
		GROUP BY monitor_id, model
	`
	rows, err := r.db.QueryContext(ctx, q, pq.Array(ids), windowDays)
	if err != nil {
		return nil, fmt.Errorf("query availability batch: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var monitorID int64
		row := &service.ChannelMonitorAvailability{WindowDays: windowDays}
		var avgLatency sql.NullFloat64
		if err := rows.Scan(&monitorID, &row.Model, &row.TotalChecks, &row.OperationalChecks, &avgLatency); err != nil {
			return nil, fmt.Errorf("scan availability batch row: %w", err)
		}
		// 批量查询多了首列 monitor_id；其余字段的可用率/平均延迟换算与单 monitor 版本一致，
		// 抽出 finalizeAvailabilityRow 复用，避免两处分别维护除法与 NullFloat 解包。
		finalizeAvailabilityRow(row, avgLatency)
		out[monitorID] = append(out[monitorID], row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- 聚合维护 ----------

// UpsertDailyRollupsFor 把 targetDate 当天（[targetDate, targetDate+1d)）的明细
// 按 (monitor_id, model, bucket_date) 聚合写入 channel_monitor_daily_rollups。
//   - 用 ON CONFLICT (monitor_id, model, bucket_date) DO UPDATE 实现幂等回填，
//     重复执行只会用最新统计覆盖；
//   - $1::date 让 PG 自动把入参 truncate 到 UTC 日期，调用方不需要预处理 targetDate。
func (r *channelMonitorRepository) UpsertDailyRollupsFor(ctx context.Context, targetDate time.Time) (int64, error) {
	const q = `
		INSERT INTO channel_monitor_daily_rollups (
		    monitor_id, model, bucket_date,
		    total_checks, ok_count,
		    operational_count, degraded_count, failed_count, error_count,
		    sum_latency_ms, count_latency,
		    sum_ping_latency_ms, count_ping_latency,
		    computed_at
		)
		SELECT
		    monitor_id,
		    model,
		    $1::date AS bucket_date,
		    COUNT(*)                                                         AS total_checks,
		    COUNT(*) FILTER (WHERE status IN ('operational','degraded'))     AS ok_count,
		    COUNT(*) FILTER (WHERE status = 'operational')                   AS operational_count,
		    COUNT(*) FILTER (WHERE status = 'degraded')                      AS degraded_count,
		    COUNT(*) FILTER (WHERE status = 'failed')                        AS failed_count,
		    COUNT(*) FILTER (WHERE status = 'error')                         AS error_count,
		    COALESCE(SUM(latency_ms) FILTER (WHERE latency_ms IS NOT NULL), 0)             AS sum_latency_ms,
		    COUNT(latency_ms)                                                AS count_latency,
		    COALESCE(SUM(ping_latency_ms) FILTER (WHERE ping_latency_ms IS NOT NULL), 0)   AS sum_ping_latency_ms,
		    COUNT(ping_latency_ms)                                           AS count_ping_latency,
		    NOW()
		FROM channel_monitor_histories
		WHERE checked_at >= $1::date
		  AND checked_at <  ($1::date + INTERVAL '1 day')
		GROUP BY monitor_id, model
		ON CONFLICT (monitor_id, model, bucket_date) DO UPDATE SET
		    total_checks        = EXCLUDED.total_checks,
		    ok_count            = EXCLUDED.ok_count,
		    operational_count   = EXCLUDED.operational_count,
		    degraded_count      = EXCLUDED.degraded_count,
		    failed_count        = EXCLUDED.failed_count,
		    error_count         = EXCLUDED.error_count,
		    sum_latency_ms      = EXCLUDED.sum_latency_ms,
		    count_latency       = EXCLUDED.count_latency,
		    sum_ping_latency_ms = EXCLUDED.sum_ping_latency_ms,
		    count_ping_latency  = EXCLUDED.count_ping_latency,
		    computed_at         = NOW()
	`
	res, err := r.db.ExecContext(ctx, q, targetDate)
	if err != nil {
		return 0, fmt.Errorf("upsert daily rollups for %s: %w", targetDate.Format("2006-01-02"), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected (upsert rollups): %w", err)
	}
	return n, nil
}

// DeleteRollupsBefore 物理删 bucket_date < beforeDate 的聚合行，同样分批。
func (r *channelMonitorRepository) DeleteRollupsBefore(ctx context.Context, beforeDate time.Time) (int64, error) {
	return deleteChannelMonitorBatched(ctx, r.db, channelMonitorPruneRollupSQL, beforeDate)
}

// channelMonitorPruneBatchSize 单批删除上限。与 ops_cleanup_service 保持一致的 5000，
// 在大表上按 id 小批删可以避免长事务和 WAL 堆积。
const channelMonitorPruneBatchSize = 5000

// channelMonitorPruneHistorySQL 分批物理删明细表过期行。
const channelMonitorPruneHistorySQL = `
WITH batch AS (
    SELECT id FROM channel_monitor_histories
    WHERE checked_at < $1
    ORDER BY id
    LIMIT $2
)
DELETE FROM channel_monitor_histories
WHERE id IN (SELECT id FROM batch)
`

// channelMonitorPruneRollupSQL 分批物理删 rollup 表过期行。bucket_date 需要 ::date 转型
// 保证与 DATE 列一致比较。
const channelMonitorPruneRollupSQL = `
WITH batch AS (
    SELECT id FROM channel_monitor_daily_rollups
    WHERE bucket_date < $1::date
    ORDER BY id
    LIMIT $2
)
DELETE FROM channel_monitor_daily_rollups
WHERE id IN (SELECT id FROM batch)
`

// deleteChannelMonitorBatched 循环执行分批 DELETE，直到影响行为 0。返回累计删除行数。
// cutoff 由调用方按列类型传入（明细用 time.Time 对 TIMESTAMPTZ，rollup 用 time.Time SQL 侧 ::date 转型）。
func deleteChannelMonitorBatched(ctx context.Context, db *sql.DB, query string, cutoff time.Time) (int64, error) {
	var total int64
	for {
		res, err := db.ExecContext(ctx, query, cutoff, channelMonitorPruneBatchSize)
		if err != nil {
			return total, fmt.Errorf("channel_monitor prune batch: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("channel_monitor prune rows affected: %w", err)
		}
		total += affected
		if affected == 0 {
			break
		}
	}
	return total, nil
}

// LoadAggregationWatermark 读 watermark 表（id=1）。
// watermark 表不是 ent schema（只有一行），直接走原生 SQL。
//   - 行不存在或 last_aggregated_date IS NULL：返回 (nil, nil)，由调用方决定首次回填策略
func (r *channelMonitorRepository) LoadAggregationWatermark(ctx context.Context) (*time.Time, error) {
	const q = `SELECT last_aggregated_date FROM channel_monitor_aggregation_watermark WHERE id = 1`
	var t sql.NullTime
	if err := r.db.QueryRowContext(ctx, q).Scan(&t); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("load aggregation watermark: %w", err)
	}
	if !t.Valid {
		return nil, nil
	}
	return &t.Time, nil
}

// UpdateAggregationWatermark 更新 watermark（UPSERT 到 id=1）。
// $1::date 让 PG 把入参 truncate 到 UTC 日期，与 last_aggregated_date 列的 DATE 类型一致。
func (r *channelMonitorRepository) UpdateAggregationWatermark(ctx context.Context, date time.Time) error {
	const q = `
		INSERT INTO channel_monitor_aggregation_watermark (id, last_aggregated_date, updated_at)
		VALUES (1, $1::date, NOW())
		ON CONFLICT (id) DO UPDATE SET
		    last_aggregated_date = EXCLUDED.last_aggregated_date,
		    updated_at           = NOW()
	`
	if _, err := r.db.ExecContext(ctx, q, date); err != nil {
		return fmt.Errorf("update aggregation watermark: %w", err)
	}
	return nil
}

// ---------- helpers ----------

func entToServiceMonitor(row *dbent.ChannelMonitor) *service.ChannelMonitor {
	if row == nil {
		return nil
	}
	extras := row.ExtraModels
	if extras == nil {
		extras = []string{}
	}
	headers := make(map[string]string, len(row.ExtraHeaders))
	for key, value := range row.ExtraHeaders {
		headers[key] = value
	}
	duplicateOperationID := headers[service.ChannelMonitorDuplicateOperationIDMetadataKey]
	delete(headers, service.ChannelMonitorDuplicateOperationIDMetadataKey)
	var credentialScope *service.ChannelMonitorBudgetCredentialScope
	if raw := headers[service.ChannelMonitorBudgetCredentialScopeMetadataKey]; len(raw) <= 4096 && raw != "" {
		if err := json.Unmarshal([]byte(raw), &credentialScope); err != nil {
			credentialScope = nil
		}
	}
	delete(headers, service.ChannelMonitorBudgetCredentialScopeMetadataKey)
	out := &service.ChannelMonitor{
		ID:                    row.ID,
		Name:                  row.Name,
		Provider:              string(row.Provider),
		APIMode:               defaultAPIModeRepo(row.APIMode),
		Endpoint:              row.Endpoint,
		APIKey:                row.APIKeyEncrypted, // 仍为密文，service 层负责解密
		PrimaryModel:          row.PrimaryModel,
		ExtraModels:           extras,
		GroupName:             row.GroupName,
		Enabled:               row.Enabled,
		IntervalSeconds:       row.IntervalSeconds,
		JitterSeconds:         row.JitterSeconds,
		LastCheckedAt:         row.LastCheckedAt,
		CreatedBy:             row.CreatedBy,
		CreatedAt:             row.CreatedAt,
		UpdatedAt:             row.UpdatedAt,
		ExtraHeaders:          headers,
		BodyOverrideMode:      row.BodyOverrideMode,
		BodyOverride:          row.BodyOverride,
		CheckMode:             defaultCheckModeRepo(row.CheckMode),
		DuplicateOperationID:  duplicateOperationID,
		BudgetCredentialScope: credentialScope,
	}
	if row.TemplateID != nil {
		id := *row.TemplateID
		out.TemplateID = &id
	}
	if row.AccountID != nil {
		id := *row.AccountID
		out.AccountID = &id
	}
	return out
}

func channelMonitorHeadersForPersistence(m *service.ChannelMonitor) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	headers := make(map[string]string, len(m.ExtraHeaders)+1)
	for key, value := range m.ExtraHeaders {
		if key == service.ChannelMonitorDuplicateOperationIDMetadataKey || key == service.ChannelMonitorBudgetCredentialScopeMetadataKey {
			continue
		}
		headers[key] = value
	}
	if operationID := strings.TrimSpace(m.DuplicateOperationID); operationID != "" {
		headers[service.ChannelMonitorDuplicateOperationIDMetadataKey] = operationID
	}
	if len(service.ValidatedChannelMonitorBudgetCredentials(m)) > 0 {
		if raw, err := json.Marshal(m.BudgetCredentialScope); err == nil {
			headers[service.ChannelMonitorBudgetCredentialScopeMetadataKey] = string(raw)
		}
	}
	return headers
}

// emptyHeadersIfNilRepo 与 service.emptyHeadersIfNil 功能一致，
// repo 独立一份避免 import 循环。
func emptyHeadersIfNilRepo(h map[string]string) map[string]string {
	if h == nil {
		return map[string]string{}
	}
	return h
}

// defaultBodyModeRepo 空串归一为 off（同上不循环）。
func defaultBodyModeRepo(mode string) string {
	if mode == "" {
		return "off"
	}
	return mode
}

func defaultAPIModeRepo(apiMode string) string {
	if apiMode == "" {
		return "chat_completions"
	}
	return apiMode
}

// defaultCheckModeRepo 空串归一为 probe（存量行有列默认值，这里兜底防御）。
func defaultCheckModeRepo(checkMode string) string {
	if checkMode == "" {
		return "probe"
	}
	return checkMode
}

func emptySliceIfNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
