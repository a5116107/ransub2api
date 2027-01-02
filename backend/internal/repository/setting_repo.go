package repository

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/setting"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// SetContentModerationConfig holds live group rows until the setting is written.
// Deletion takes FOR UPDATE on the group before cleaning this setting, so both
// operations follow the same lock order: groups, then settings.
func (r *settingRepository) SetContentModerationConfig(ctx context.Context, value string, groupIDs []int64) error {
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, ent.ErrTxStarted) {
		return err
	}
	client := r.client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	if err := lockLiveGroups(ctx, client, groupIDs); err != nil {
		return err
	}
	if err := lockMonitoringCoveragePlanWrite(ctx, client); err != nil {
		return err
	}
	now := time.Now()
	if err := client.Setting.Create().SetKey(service.SettingKeyContentModerationConfig).
		SetValue(value).SetUpdatedAt(now).OnConflictColumns(setting.FieldKey).
		UpdateNewValues().Exec(ctx); err != nil {
		return err
	}
	if err := validateMonitoringCoverageJevWrite(ctx, client); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

// CompareAndSetContentModerationConfig prevents stale JSON writes across instances.
// Group locks keep the existing deletion lock order; the conditional UPDATE is atomic.
func (r *settingRepository) CompareAndSetContentModerationConfig(ctx context.Context, value, previous string, groupIDs []int64) error {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	client := tx.Client()
	if err := lockLiveGroups(ctx, client, groupIDs); err != nil {
		return err
	}
	if err := lockMonitoringCoveragePlanWrite(ctx, client); err != nil {
		return err
	}
	if previous == "" {
		// Initialize only an absent setting; Ignore preserves any concurrently created row.
		if err := client.Setting.Create().SetKey(service.SettingKeyContentModerationConfig).SetValue("").
			OnConflictColumns(setting.FieldKey).Ignore().Exec(ctx); err != nil {
			return err
		}
	}
	count, err := client.Setting.Update().Where(setting.KeyEQ(service.SettingKeyContentModerationConfig), setting.ValueEQ(previous)).
		SetValue(value).SetUpdatedAt(time.Now()).Save(ctx)
	if err != nil {
		return err
	}
	if count != 1 {
		return service.ErrContentModerationConfigConflict
	}
	if err := validateMonitoringCoverageJevWrite(ctx, client); err != nil {
		return err
	}
	return tx.Commit()
}

type settingRepository struct {
	client *ent.Client
}

func NewSettingRepository(client *ent.Client) service.SettingRepository {
	return &settingRepository{client: client}
}

func (r *settingRepository) Get(ctx context.Context, key string) (*service.Setting, error) {
	m, err := r.client.Setting.Query().Where(setting.KeyEQ(key)).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, service.ErrSettingNotFound
		}
		return nil, err
	}
	return &service.Setting{
		ID:        m.ID,
		Key:       m.Key,
		Value:     m.Value,
		UpdatedAt: m.UpdatedAt,
	}, nil
}

func (r *settingRepository) GetValue(ctx context.Context, key string) (string, error) {
	setting, err := r.Get(ctx, key)
	if err != nil {
		return "", err
	}
	return setting.Value, nil
}

func (r *settingRepository) Set(ctx context.Context, key, value string) error {
	if key == service.SettingKeyOAuthAutoConfig {
		return r.saveAutoConfigWithEvent(ctx, value)
	}
	if key == service.SettingKeyChannelMonitorEnabled || key == service.SettingKeyChannelMonitorMode || key == service.SettingKeyContentModerationConfig || key == service.SettingKeyRiskControlEnabled {
		return r.SetMultiple(ctx, map[string]string{key: value})
	}
	now := time.Now()
	return r.client.Setting.
		Create().
		SetKey(key).
		SetValue(value).
		SetUpdatedAt(now).
		OnConflictColumns(setting.FieldKey).
		UpdateNewValues().
		Exec(ctx)
}

// CompareAndSetPrioritySchedulingConfig keeps an omitted-field merge atomic
// across instances. A missing row is inserted, never repaired through upsert;
// existing empty/corrupt values cannot be mistaken for an absent setting.
func (r *settingRepository) CompareAndSetPrioritySchedulingConfig(ctx context.Context, previous *string, value string) (bool, error) {
	const key = "priority_scheduling_v1"
	if previous == nil {
		_, err := r.client.Setting.Create().SetKey(key).SetValue(value).SetUpdatedAt(time.Now()).Save(ctx)
		if ent.IsConstraintError(err) {
			return false, nil
		}
		return err == nil, err
	}
	n, err := r.client.Setting.Update().Where(setting.KeyEQ(key), setting.ValueEQ(*previous)).
		SetValue(value).SetUpdatedAt(time.Now()).Save(ctx)
	return n == 1, err
}

// ReplaceExistingAdminAPIKey 原子轮换仍存在的旧版管理员密钥。
// 受影响行数为零表示密钥已被删除或不存在，绝不能通过 upsert 重新创建。
func (r *settingRepository) ReplaceExistingAdminAPIKey(ctx context.Context, value string) (bool, error) {
	n, err := r.client.Setting.Update().
		Where(setting.KeyEQ(service.SettingKeyAdminAPIKey), setting.ValueNEQ("")).
		SetValue(value).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (r *settingRepository) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	settings, err := r.client.Setting.Query().Where(setting.KeyIn(keys...)).All(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]string)
	for _, s := range settings {
		result[s.Key] = s.Value
	}
	return result, nil
}

func (r *settingRepository) SetMultiple(ctx context.Context, settings map[string]string) error {
	if len(settings) == 0 {
		return nil
	}

	write := func(client *ent.Client) error {
		now := time.Now()
		builders := make([]*ent.SettingCreate, 0, len(settings))
		keys := make([]string, 0, len(settings))
		for key := range settings {
			if key != service.SettingKeySubsitesEnabled {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		// Owner writes lock the subsite gate before opening-policy rows.
		if _, ok := settings[service.SettingKeySubsitesEnabled]; ok {
			keys = append([]string{service.SettingKeySubsitesEnabled}, keys...)
		}
		for _, key := range keys {
			builders = append(builders, client.Setting.Create().SetKey(key).SetValue(settings[key]).SetUpdatedAt(now))
		}
		return client.Setting.CreateBulk(builders...).OnConflictColumns(setting.FieldKey).UpdateNewValues().Exec(ctx)
	}
	_, enabled := settings[service.SettingKeyChannelMonitorEnabled]
	_, mode := settings[service.SettingKeyChannelMonitorMode]
	_, moderation := settings[service.SettingKeyContentModerationConfig]
	_, risk := settings[service.SettingKeyRiskControlEnabled]
	if enabled || mode || moderation || risk {
		return withMonitoringCoverageWrite(ctx, r.client, write, func(ctx context.Context, tx sqlQueryer) error {
			if enabled || mode {
				if err := validateMonitoringCoverageRuntimeWrite(ctx, tx); err != nil {
					return err
				}
			}
			if moderation || risk {
				return validateMonitoringCoverageJevWrite(ctx, tx)
			}
			return nil
		})
	}
	return write(r.client)
}

func (r *settingRepository) GetAll(ctx context.Context) (map[string]string, error) {
	settings, err := r.client.Setting.Query().All(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]string)
	for _, s := range settings {
		result[s.Key] = s.Value
	}
	return result, nil
}

func (r *settingRepository) Delete(ctx context.Context, key string) error {
	if key == service.SettingKeyContentModerationConfig || key == service.SettingKeyRiskControlEnabled {
		return withMonitoringCoverageWrite(ctx, r.client, func(client *ent.Client) error {
			_, err := client.Setting.Delete().Where(setting.KeyEQ(key)).Exec(ctx)
			return err
		}, validateMonitoringCoverageJevWrite)
	}
	if key == service.SettingKeyChannelMonitorEnabled || key == service.SettingKeyChannelMonitorMode {
		return withMonitoringCoverageWrite(ctx, r.client, func(client *ent.Client) error {
			_, err := client.Setting.Delete().Where(setting.KeyEQ(key)).Exec(ctx)
			return err
		}, validateMonitoringCoverageRuntimeWrite)
	}
	_, err := r.client.Setting.Delete().Where(setting.KeyEQ(key)).Exec(ctx)
	return err
}

func withMonitoringCoverageWrite(ctx context.Context, client *ent.Client, write func(*ent.Client) error, validate func(context.Context, sqlQueryer) error) error {
	client = clientFromContext(ctx, client)
	tx, err := client.Tx(ctx)
	if err != nil && !errors.Is(err, ent.ErrTxStarted) {
		return err
	}
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	if err := lockMonitoringCoveragePlanWrite(ctx, client); err != nil {
		return err
	}
	if err := write(client); err != nil {
		return err
	}
	if err := validate(ctx, client); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}
