package repository

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// The transport retains the existing shared lease lifecycle. This adapter
// changes its authority to the same SQL budget used by regional grants.
func (c *regionalConcurrencyCache) acquireUpstreamKeySlot(ctx context.Context, revision int64, digest, fingerprint, request string) (slots.Resource, int, error) {
	if c.runtimeFailed.Load() {
		return slots.Resource{}, 0, service.ErrUpstreamKeyPolicy
	}
	tx, err := c.database().BeginTx(ctx, nil)
	if err != nil {
		return slots.Resource{}, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if c.primary != nil && c.primary.GrantGuard != nil {
		if err := c.primary.GrantGuard(ctx, tx); err != nil {
			return slots.Resource{}, 0, err
		}
	}
	resource, limited, err := c.upstreamKeyResourceTx(ctx, tx, revision, digest, fingerprint)
	if err != nil {
		if limited && errors.Is(err, slots.ErrUnavailable) {
			return resource, 0, nil
		}
		return resource, 0, err
	}
	if !limited {
		return resource, 2, nil
	}
	if strings.HasPrefix(request, "video:") {
		record, readErr := c.scanRegionalAsyncVideoRecord(tx.QueryRowContext(ctx, regionalAsyncVideoSelect+` WHERE member=$1 FOR UPDATE`, request))
		if errors.Is(readErr, sql.ErrNoRows) {
			return resource, 0, service.ErrUpstreamKeyPolicy
		}
		if readErr != nil {
			return resource, 0, readErr
		}
		if record.Fenced {
			return resource, 0, service.ErrUpstreamKeyPolicy
		}
		matched := false
		for _, planned := range record.Lease.Resources {
			if planned.Fingerprint == fingerprint && planned.ResourceID == resource.ID {
				matched = true
				break
			}
		}
		if !matched {
			return resource, 0, service.ErrUpstreamKeyPolicy
		}
	}
	ok, err := c.acquireTx(ctx, tx, resource, request, 0)
	if err != nil {
		return resource, 0, err
	}
	if !ok {
		// A refused attempt changed no ownership. Roll back its row locks rather
		// than forcing a durable commit for every contender on a full budget.
		return resource, 0, nil
	}
	if err = tx.Commit(); err != nil {
		return resource, 0, err
	}
	return resource, 1, nil
}

func (c *regionalConcurrencyCache) upstreamKeyResource(ctx context.Context, revision int64, digest, fingerprint string) (slots.Resource, bool, error) {
	if c == nil || (c.primary == nil) == (c.local == nil) || c.database() == nil || c.runtimeFailed.Load() {
		return slots.Resource{}, false, service.ErrUpstreamKeyPolicy
	}
	tx, err := c.database().BeginTx(ctx, nil)
	if err != nil {
		return slots.Resource{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	return c.upstreamKeyResourceTx(ctx, tx, revision, digest, fingerprint)
}

func (c *regionalConcurrencyCache) upstreamKeyResourceTx(ctx context.Context, tx *sql.Tx, revision int64, digest, fingerprint string) (slots.Resource, bool, error) {
	if c.primary != nil {
		return c.primary.UpstreamResourceTx(ctx, tx, revision, digest, fingerprint)
	}
	return c.local.UpstreamResourceTx(ctx, tx, revision, digest, fingerprint)
}

func (c *regionalConcurrencyCache) persistentUpstreamKeyAuthority() string {
	if c.primary != nil {
		return "regional:primary"
	}
	return "regional:local:" + c.region()
}

func (c *regionalConcurrencyCache) upstreamKeyHeld(ctx context.Context, r slots.Resource, request string) (bool, error) {
	if c.runtimeFailed.Load() {
		return false, service.ErrUpstreamKeyPolicy
	}
	if c.primary != nil {
		return c.primary.Held(ctx, r, request)
	}
	return c.local.Held(ctx, r, request)
}

// Only a new physical send checks current policy/freshness. Holding an already
// admitted media session does not reallocate it or depend on a new grant.
func (c *regionalConcurrencyCache) confirmPersistentUpstreamPolicy(ctx context.Context, revision int64, digest string, resources []service.PersistentUpstreamKeyResource) error {
	tx, err := c.database().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, held := range resources {
		r, limited, err := c.upstreamKeyResourceTx(ctx, tx, revision, digest, held.Fingerprint)
		if err != nil {
			return err
		}
		if !limited || r.ID != held.ResourceID {
			return service.ErrUpstreamKeyPolicy
		}
	}
	return nil
}

func (c *regionalConcurrencyCache) releaseUpstreamKeySlot(ctx context.Context, r slots.Resource, request string) error {
	tx, err := c.database().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := c.releaseTx(ctx, tx, r, request); err != nil {
		return err
	}
	return tx.Commit()
}

func sortedMediaKeys(resources []service.PersistentUpstreamKeyResource) []service.PersistentUpstreamKeyResource {
	ordered := append([]service.PersistentUpstreamKeyResource(nil), resources...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ResourceID < ordered[j].ResourceID })
	return ordered
}

// Live and video releases commit the exact Key members alongside their owner.
func (c *regionalConcurrencyCache) releaseMediaKeyTx(ctx context.Context, tx *sql.Tx, lease *service.PersistentUpstreamKeyLease) error {
	for _, resource := range sortedMediaKeys(lease.Resources) {
		if err := c.releaseTx(ctx, tx, slots.Resource{Kind: "upstream_key", ID: resource.ResourceID, Fingerprint: resource.Fingerprint}, lease.Member); err != nil {
			return err
		}
	}
	return nil
}
