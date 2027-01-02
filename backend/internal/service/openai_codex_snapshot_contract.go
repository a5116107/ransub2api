package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const CodexUsageObservationVersionKey = "codex_usage_observed_at_ns"
const CodexUsageFieldVersionsKey = "codex_usage_field_versions"

func IsCodexUsageFieldKey(key string) bool {
	return strings.HasPrefix(key, "codex_5h_") || strings.HasPrefix(key, "codex_7d_") ||
		strings.HasPrefix(key, "codex_primary_") || strings.HasPrefix(key, "codex_secondary_")
}

// CodexUsageFieldVersions retains each present field's original observation.
// Coalesced packets may contain several generations; their overall timestamp
// must never be used to restamp an already versioned field.
func CodexUsageFieldVersions(updates map[string]any, observed time.Time) map[string]any {
	original, _ := updates[CodexUsageFieldVersionsKey].(map[string]any)
	versions := make(map[string]any)
	for key := range updates {
		if !IsCodexUsageFieldKey(key) {
			continue
		}
		version, err := strconv.ParseInt(fmt.Sprint(original[key]), 10, 64)
		if err != nil || version <= 0 {
			version = observed.UnixNano()
		}
		versions[key] = strconv.FormatInt(version, 10)
	}
	return versions
}

func IsCodexUsageExtraKey(key string) bool {
	return key == "codex_usage_updated_at" || key == CodexUsageObservationVersionKey ||
		key == CodexUsageFieldVersionsKey || IsCodexUsageFieldKey(key)
}

// The callback runs while the shared database publication locks are held.
// Rebuilders and feedback publishers must not restore stale usage metadata.
type LatestSchedulerAccountsRepository interface {
	WithLatestSchedulerAccounts(context.Context, []int64, func([]Account) error) error
}

type codexOrderedSchedulerCache struct {
	SchedulerCache
	source LatestSchedulerAccountsRepository
}

// Keep the cache's existing bulk-read capability through the publication
// wrapper; candidate hydration must not turn one MGET into N round trips.
func (c *codexOrderedSchedulerCache) GetAccounts(ctx context.Context, ids []int64) (map[int64]*Account, error) {
	if reader, ok := c.SchedulerCache.(schedulerAccountBatchReader); ok {
		return reader.GetAccounts(ctx, ids)
	}
	accounts := make(map[int64]*Account, len(ids))
	for _, id := range ids {
		account, err := c.GetAccount(ctx, id)
		if err != nil {
			return nil, err
		}
		if account != nil {
			accounts[id] = account
		}
	}
	return accounts, nil
}

func (c *codexOrderedSchedulerCache) SetAccount(ctx context.Context, a *Account) error {
	if a == nil {
		return nil
	}
	return c.source.WithLatestSchedulerAccounts(ctx, []int64{a.ID}, func(fresh []Account) error {
		for i := range fresh {
			current := &fresh[i]
			if current.ID != a.ID {
				continue
			}
			if isOutboxRetryPublication(ctx) {
				// A delayed retry publishes the entire locked row, including hard
				// eligibility and credentials, not the object it read before waiting.
				return c.SchedulerCache.SetAccount(ctx, current)
			}
			// An ordinary event or request can finish after the pool refresh was
			// acknowledged. Merge runtime feedback, never the caller's pool state.
			merged := *a
			merged.Extra = make(map[string]any, len(a.Extra)+len(current.Extra))
			for k, v := range a.Extra {
				if !IsCodexUsageExtraKey(k) {
					merged.Extra[k] = v
				}
			}
			for k, v := range current.Extra {
				if IsCodexUsageExtraKey(k) {
					merged.Extra[k] = v
				}
			}
			for _, key := range UpstreamPoolManagedKeys() {
				if value, ok := current.Extra[key]; ok {
					merged.Extra[key] = value
				} else {
					delete(merged.Extra, key)
				}
			}
			return c.SchedulerCache.SetAccount(ctx, &merged)
		}
		return c.DeleteAccount(ctx, a.ID)
	})
}

func (c *codexOrderedSchedulerCache) SetSnapshot(ctx context.Context, b SchedulerBucket, t SchedulerBucketWriteToken, accounts []Account) error {
	return c.withLatestSnapshotAccounts(ctx, b, schedulerMemberIDs(accounts), func(fresh []Account) error {
		return c.SchedulerCache.SetSnapshot(ctx, b, t, fresh)
	})
}
func (c *codexOrderedSchedulerCache) SetSnapshotAndReturnAccountIDs(ctx context.Context, b SchedulerBucket, t SchedulerBucketWriteToken, accounts []Account) ([]int64, error) {
	var ids []int64
	err := c.withLatestSnapshotAccounts(ctx, b, schedulerMemberIDs(accounts), func(fresh []Account) error {
		if writer, ok := c.SchedulerCache.(schedulerSnapshotAccountIDWriter); ok {
			var err error
			ids, err = writer.SetSnapshotAndReturnAccountIDs(ctx, b, t, fresh)
			return err
		}
		if err := c.SchedulerCache.SetSnapshot(ctx, b, t, fresh); err != nil {
			return err
		}
		ids = schedulerMemberIDs(fresh)
		return nil
	})
	return ids, err
}

func schedulerMemberIDs(accounts []Account) []int64 {
	ids := make([]int64, len(accounts))
	for i := range accounts {
		ids[i] = accounts[i].ID
	}
	return ids
}

// A rebuild's initial query can precede a committed disable, credential edit or
// BPS/quality change. Unlike request feedback, it has no runtime fields to merge:
// publish the complete row read under the shared account fence, in input order.
// Keep this separate from SetAccount's request-feedback merge contract.
func (c *codexOrderedSchedulerCache) withLatestSnapshotAccounts(ctx context.Context, b SchedulerBucket, ids []int64, publish func([]Account) error) error {
	return c.source.WithLatestSchedulerAccounts(ctx, ids, func(fresh []Account) error {
		byID := make(map[int64]Account, len(fresh))
		for _, account := range fresh {
			byID[account.ID] = account
		}
		ordered := make([]Account, 0, len(ids))
		for _, id := range ids {
			if current, exists := byID[id]; exists {
				ordered = append(ordered, current)
			}
		}
		if isOutboxRetryPublication(ctx) {
			ordered = filterOutboxRetryBucketAccounts(ctx, b, ordered)
		}
		return publish(ordered)
	})
}

func (c *codexOrderedSchedulerCache) SetSnapshotByAccountIDs(ctx context.Context, b SchedulerBucket, t SchedulerBucketWriteToken, ids []int64) error {
	// A deletion may have completed between the first bucket and this one.
	// Reuse the encoded metadata, not an unfenced list of old members.
	return c.withLatestSnapshotAccounts(ctx, b, ids, func(fresh []Account) error {
		if writer, ok := c.SchedulerCache.(schedulerSnapshotAccountIDWriter); ok {
			return writer.SetSnapshotByAccountIDs(ctx, b, t, schedulerMemberIDs(fresh))
		}
		return c.SchedulerCache.SetSnapshot(ctx, b, t, fresh)
	})
}
