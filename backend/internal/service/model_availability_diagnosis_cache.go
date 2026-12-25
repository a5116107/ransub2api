package service

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	defaultModelAvailabilityDiagnosisCacheTTL = 5 * time.Second
	modelAvailabilityDiagnosisCacheMaxEntries = 1024
	modelAvailabilityDiagnosisMaxKeyBytes     = 2048
)

// Simple mode can query all accounts and still apply the requesting group's
// model allowlist. Keep both scopes and every input read by the support check.
func modelAvailabilityDiagnosisKey(ctx context.Context, platform, model string, queryGroupID, requestGroupID *int64, includeGrouped bool) string {
	source, _ := CompositeRouteSourceFromContext(ctx)
	publicModel, _ := RequestedPublicModelFromContext(ctx)
	thinking, hasThinking := ThinkingEnabledFromContext(ctx)
	primary, _ := primaryOnlyGroupFromContext(ctx)
	if len(platform)+len(model)+len(source)+len(publicModel) > modelAvailabilityDiagnosisMaxKeyBytes {
		return ""
	}
	group := func(id *int64) string {
		if id == nil {
			return ""
		}
		return strconv.FormatInt(*id, 10)
	}
	var accounts []byte
	for _, id := range apiKeyAccountIDs(ctx) {
		accounts = strconv.AppendInt(accounts, id, 10)
		accounts = append(accounts, ',')
	}
	key := strings.Join([]string{
		strconv.Quote(platform), strconv.Quote(model), strconv.Quote(source), strconv.Quote(publicModel),
		group(queryGroupID), group(requestGroupID), strconv.FormatBool(includeGrouped), strconv.FormatInt(primary, 10),
		strconv.FormatBool(hasThinking), strconv.FormatBool(thinking), string(accounts),
	}, "|")
	if len(key) > modelAvailabilityDiagnosisMaxKeyBytes {
		return ""
	}
	return key
}

func incompleteModelAvailabilityDiagnosis() ModelAvailabilityDiagnosis {
	return ModelAvailabilityDiagnosis{HasAccountsInPool: true, HasModelSupport: true}
}

type modelAvailabilityDiagnosisCacheEntry struct {
	diagnosis ModelAvailabilityDiagnosis
	expiresAt time.Time
}

// modelAvailabilityDiagnosisCache is an in-process, TTL-bounded cache with
// singleflight de-duplication for the "no available accounts" diagnosis.
// Concurrent misses for the same key share one database query instead of each
// issuing its own. The zero value is ready to use.
type modelAvailabilityDiagnosisCache struct {
	mu      sync.Mutex
	entries map[string]modelAvailabilityDiagnosisCacheEntry
	sf      singleflight.Group
}

// Concurrent misses share the repository lookup. A canceled waiter can exit
// without canceling another request's query. Only complete diagnoses without
// active reset times can outlive that lookup: an early unblock must take
// effect on the next request, even when the recorded reset is hours away.
func (c *modelAvailabilityDiagnosisCache) getOrLoad(ctx context.Context, key string, load func() ModelAvailabilityDiagnosis) ModelAvailabilityDiagnosis {
	if ctx.Err() != nil {
		return incompleteModelAvailabilityDiagnosis()
	}
	if key == "" {
		diagnosis := load()
		if ctx.Err() != nil {
			return incompleteModelAvailabilityDiagnosis()
		}
		return diagnosis
	}
	if diagnosis, ok := c.get(key, time.Now()); ok {
		return diagnosis
	}
	result := c.sf.DoChan(key, func() (any, error) {
		if diagnosis, ok := c.get(key, time.Now()); ok {
			return diagnosis, nil
		}
		diagnosis := load()
		if ctx.Err() != nil {
			return incompleteModelAvailabilityDiagnosis(), nil
		}
		if diagnosis.Complete && diagnosis.ModelRateLimitedAccounts == 0 {
			c.set(key, diagnosis, time.Now())
		}
		return diagnosis, nil
	})
	select {
	case <-ctx.Done():
		return incompleteModelAvailabilityDiagnosis()
	case r := <-result:
		diagnosis, ok := r.Val.(ModelAvailabilityDiagnosis)
		if r.Err != nil || !ok {
			return incompleteModelAvailabilityDiagnosis()
		}
		if diagnosis.EarliestRateLimitResetAt != nil {
			reset := *diagnosis.EarliestRateLimitResetAt
			diagnosis.EarliestRateLimitResetAt = &reset
		}
		return diagnosis
	}
}

func (c *modelAvailabilityDiagnosisCache) get(key string, now time.Time) (ModelAvailabilityDiagnosis, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return ModelAvailabilityDiagnosis{}, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		return ModelAvailabilityDiagnosis{}, false
	}
	return entry.diagnosis, true
}

func (c *modelAvailabilityDiagnosisCache) set(key string, diagnosis ModelAvailabilityDiagnosis, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]modelAvailabilityDiagnosisCacheEntry)
	}
	if len(c.entries) >= modelAvailabilityDiagnosisCacheMaxEntries {
		var oldestKey string
		var oldest time.Time
		for candidate, entry := range c.entries {
			if !now.Before(entry.expiresAt) {
				delete(c.entries, candidate)
			} else if oldest.IsZero() || entry.expiresAt.Before(oldest) {
				oldestKey, oldest = candidate, entry.expiresAt
			}
		}
		if len(c.entries) >= modelAvailabilityDiagnosisCacheMaxEntries {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = modelAvailabilityDiagnosisCacheEntry{diagnosis: diagnosis, expiresAt: now.Add(defaultModelAvailabilityDiagnosisCacheTTL)}
}
