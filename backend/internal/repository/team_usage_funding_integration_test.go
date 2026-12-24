//go:build integration

package repository

import (
	"database/sql"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestTeamUsageFundingSQL(t *testing.T) {
	ctx := t.Context()
	ledger, base, _, client := durableBillingFixture(t)
	db := ledger.db
	team, key := fundingTeam(t, ledger, base.UserID)
	group := mustCreateGroup(t, client, &service.Group{Name: "reservation-budget", Platform: service.PlatformOpenAI, RateMultiplier: 1})
	r := RequireFixtureType[*apiKeyRepository](t, NewAPIKeyRepository(client, db))
	_, err := db.ExecContext(ctx, "UPDATE api_keys SET group_id=$1 WHERE id=$2", group.ID, key)
	require.NoError(t, err)
	require.NoError(t, NewSettingRepository(client).Set(ctx, "teams_enabled", "true"))

	for _, tc := range []struct {
		name, sql string
		params    []any
		want      error
	}{
		{"wallet", "UPDATE teams SET balance=.01000001,daily_limit_usd=NULL,monthly_limit_usd=NULL WHERE id=$1", []any{team}, service.ErrTeamFundingBalance},
		{"day", "UPDATE teams SET balance=20,daily_limit_usd=.01000001,monthly_limit_usd=NULL,daily_usage_usd=1,daily_window_start=NOW()-INTERVAL '2 days' WHERE id=$1", []any{team}, service.ErrTeamFundingBudget},
		{"month", "UPDATE teams SET daily_limit_usd=NULL,monthly_limit_usd=.01000001,monthly_usage_usd=1,monthly_window_start=NOW()-INTERVAL '2 months' WHERE id=$1", []any{team}, service.ErrTeamFundingBudget},
		{"member", "WITH t AS (UPDATE teams SET monthly_limit_usd=NULL WHERE id=$1 RETURNING id) UPDATE team_members SET quota_limit=.01000001 FROM t WHERE team_id=t.id", []any{team}, service.ErrTeamFundingBudget},
		{"key-quota", "WITH m AS (UPDATE team_members SET quota_limit=0 WHERE team_id=$1) UPDATE api_keys SET quota=.01000001 WHERE id=$2", []any{team, key}, service.ErrAPIKeyQuotaExhausted},
		{"key-5h", "UPDATE api_keys SET quota=0,rate_limit_5h=.01000001,usage_5h=1,window_5h_start=NOW()-INTERVAL '6 hours' WHERE id=$1", []any{key}, service.ErrAPIKeyRateLimit5hExceeded},
		{"key-1d", "UPDATE api_keys SET rate_limit_5h=0,rate_limit_1d=.01000001,usage_1d=1,window_1d_start=NOW()-INTERVAL '2 days' WHERE id=$1", []any{key}, service.ErrAPIKeyRateLimit1dExceeded},
		{"key-7d", "UPDATE api_keys SET rate_limit_1d=0,rate_limit_7d=.01000001,usage_7d=1,window_7d_start=NOW()-INTERVAL '8 days' WHERE id=$1", []any{key}, service.ErrAPIKeyRateLimit7dExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ExecContext(ctx, tc.sql, tc.params...)
			require.NoError(t, err)
			type answer struct {
				f   service.TeamUsageFundingScope
				err error
			}
			out := make(chan answer, 3)
			begin := make(chan struct{})
			for range 3 {
				f := service.TeamUsageFundingScope{LeaseID: uuid.NewString(), TeamID: team, UserID: base.UserID, APIKeyID: key, GroupID: group.ID}
				go func() {
					<-begin
					_, err := r.ReserveTeamUsageFunding(ctx, f, .01000001)
					out <- answer{f, err}
				}()
			}
			close(begin)
			var winning service.TeamUsageFundingScope
			for range 3 {
				got := <-out
				if got.err == nil {
					require.Empty(t, winning.LeaseID, "only one reservation fits")
					winning = got.f
				} else {
					require.ErrorIs(t, got.err, tc.want)
				}
			}
			require.NotEmpty(t, winning.LeaseID)
			var n int
			mismatch := winning
			mismatch.APIKeyID = base.APIKeyID
			require.NoError(t, r.ReleaseTeamUsageFunding(ctx, mismatch))
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM team_request_leases").Scan(&n))
			require.Equal(t, 1, n)
			require.NoError(t, r.ReleaseTeamUsageFunding(ctx, winning))
			require.NoError(t, r.ReleaseTeamUsageFunding(ctx, winning))
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM team_request_leases").Scan(&n))
			require.Zero(t, n)
		})
	}
	f := service.TeamUsageFundingScope{LeaseID: uuid.NewString(), TeamID: team, UserID: base.UserID, APIKeyID: key, GroupID: group.ID + 1}
	_, err = r.ReserveTeamUsageFunding(ctx, f, .01)
	require.ErrorIs(t, err, service.ErrTeamFundingForbidden)

	t.Run("group-change", func(t *testing.T) {
		f.GroupID = group.ID
		extra := mustCreateGroup(t, client, &service.Group{Name: "team-extra", Platform: service.PlatformOpenAI, RateMultiplier: 1})
		_, err := db.ExecContext(ctx, `INSERT INTO api_key_groups(api_key_id,group_id) VALUES($1,$2),($1,$3)`, key, group.ID, extra.ID)
		require.NoError(t, err)
		_, err = r.ReserveTeamUsageFunding(ctx, f, .01)
		require.ErrorIs(t, err, service.ErrTeamFundingForbidden)

		// Match attachGroupIDs: a repeated primary and a deleted group do not add a second group.
		_, err = db.ExecContext(ctx, `UPDATE groups SET deleted_at=NOW() WHERE id=$1`, extra.ID)
		require.NoError(t, err)
		_, err = r.ReserveTeamUsageFunding(ctx, f, .01)
		require.NoError(t, err)
		require.NoError(t, r.ReleaseTeamUsageFunding(ctx, f))
	})
}

func TestTeamUsageFundingExactLimits(t *testing.T) {
	ctx := t.Context()
	ledger, base, _, client := durableBillingFixture(t)
	team, key := fundingTeam(t, ledger, base.UserID)
	group := mustCreateGroup(t, client, &service.Group{Name: "exact-budget", Platform: service.PlatformOpenAI, RateMultiplier: 1})
	r := RequireFixtureType[*apiKeyRepository](t, NewAPIKeyRepository(client, ledger.db))
	require.NoError(t, NewSettingRepository(client).Set(ctx, "teams_enabled", "true"))
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := ledger.db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`UPDATE api_keys SET group_id=$1 WHERE id=$2`, group.ID, key)
	exec(`INSERT INTO batch_image_money_holds(batch_id,team_id,user_id,api_key_id,hold_amount,state)
		VALUES('active',$1,$2,$3,.1,'held'),('past',$1,$2,$3,1,'released')`, team, base.UserID, key)
	exec(`UPDATE teams SET frozen_balance=.1 WHERE id=$1`, team)
	pending := service.TeamUsageFundingScope{LeaseID: uuid.NewString(), TeamID: team, UserID: base.UserID, APIKeyID: key, GroupID: group.ID}
	_, err := r.ReserveTeamUsageFunding(ctx, pending, .1)
	require.NoError(t, err)
	// The wallet already excludes the hold. Spend ceilings count both it and the pending lease.
	for _, tc := range []struct {
		name, change, restore string
		id                    int64
		want                  error
	}{
		{"wallet", "UPDATE teams SET balance=.3 WHERE id=$1", "UPDATE teams SET balance=20 WHERE id=$1", team, service.ErrTeamFundingBalance},
		{"day", "UPDATE teams SET daily_limit_usd=.4 WHERE id=$1", "UPDATE teams SET daily_limit_usd=NULL WHERE id=$1", team, service.ErrTeamFundingBudget},
		{"month", "UPDATE teams SET monthly_limit_usd=.4 WHERE id=$1", "UPDATE teams SET monthly_limit_usd=NULL WHERE id=$1", team, service.ErrTeamFundingBudget},
		{"member", "UPDATE team_members SET quota_limit=.4 WHERE team_id=$1", "UPDATE team_members SET quota_limit=0 WHERE team_id=$1", team, service.ErrTeamFundingBudget},
		{"key", "UPDATE api_keys SET quota=.4 WHERE id=$1", "UPDATE api_keys SET quota=0 WHERE id=$1", key, service.ErrAPIKeyQuotaExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(tc.change, tc.id)
			defer exec(tc.restore, tc.id)
			next := pending
			next.LeaseID = uuid.NewString()
			_, err := r.ReserveTeamUsageFunding(ctx, next, .20000001)
			require.ErrorIs(t, err, tc.want)
			_, err = r.ReserveTeamUsageFunding(ctx, next, .2)
			require.NoError(t, err)
			require.NoError(t, r.ReleaseTeamUsageFunding(ctx, next))
		})
	}
	require.NoError(t, r.ReleaseTeamUsageFunding(ctx, pending))
}

// TeamFundingHTTPFixture shares the same isolated DB and Redis lifecycle with
// external-package handler tests without a handler -> repository import cycle.
type TeamFundingHTTPFixture struct {
	DB                    *sql.DB
	Client                *dbent.Client
	Redis                 *redis.Client
	UserID, TeamID, KeyID int64
}

func NewTeamFundingHTTPFixture(t *testing.T) TeamFundingHTTPFixture {
	t.Helper()
	ledger, base, _, client := durableBillingFixture(t)
	team, key := fundingTeam(t, ledger, base.UserID)
	cache, _ := SharedConcurrencyRedisClients(t, 1)
	return TeamFundingHTTPFixture{ledger.db, client, cache[0], base.UserID, team, key}
}
