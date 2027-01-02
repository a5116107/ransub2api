//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A key_probe provider has no console credential: its balance must be derived
// from the billing-probe snapshots of the accounts bound to its linked
// channel, following the patrol rules (fresh <= 2h, divergent fresh readings
// resolve to the lowest, nothing fresh means unknown — never zero).
func TestMatureProviderKeyProbeBalanceDerivation(t *testing.T) {
	repo := &channelRepository{db: integrationDB}
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	// Delete only channels created by this test, after binding and provider cleanup.
	var channels []int64
	t.Cleanup(func() {
		for _, id := range channels {
			_, err := integrationDB.ExecContext(ctx, `DELETE FROM upstream_channels WHERE id=$1`, id)
			assert.NoError(t, err)
		}
	})
	balanceSnapshot := func(status string, received time.Time, data string) string {
		return fmt.Sprintf(`{"upstream_billing_probe_enabled":true,"upstream_billing_probe":{"status":"ok","balance":{"status":%q,"received_at":%q,"data":%s}}}`,
			status, received.UTC().Format(time.RFC3339Nano), data)
	}
	insertAccount := func(extra string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, integrationDB.QueryRowContext(ctx,
			`INSERT INTO accounts(name,platform,type,status,extra) VALUES($1,'openai','apikey','active',$2::jsonb) RETURNING id`,
			"keyprobe-fixture-"+suffix, extra).Scan(&id))
		t.Cleanup(func() {
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM upstream_channel_bindings WHERE account_id=$1`, id)
			_, _ = integrationDB.ExecContext(ctx, `DELETE FROM accounts WHERE id=$1`, id)
		})
		return id
	}
	createProvider := func(mode string) (*service.MatureProvider, int64) {
		t.Helper()
		p, err := repo.CreateMatureProvider(ctx, service.MatureProviderInput{
			Name: "KeyProbe " + suffix, SiteType: "sub2api",
			BaseURL: "https://upstream.example.com", AuthMode: mode,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = integrationDB.ExecContext(ctx, `DELETE FROM mature_providers WHERE id=$1`, p.ID) })
		var channelID int64
		require.NoError(t, integrationDB.QueryRowContext(ctx,
			`SELECT channel_id FROM provider_profit_links WHERE provider_id=$1`, p.ID).Scan(&channelID))
		channels = append(channels, channelID)
		return p, channelID
	}
	bind := func(accountID, channelID int64) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx,
			`INSERT INTO upstream_channel_bindings(account_id,channel_id,revision) VALUES($1,$2,1)`, accountID, channelID)
		require.NoError(t, err)
	}

	now := time.Now()
	newerWallet := insertAccount(balanceSnapshot("ok", now.Add(-2*time.Minute), `{"remaining":11000,"unit":"CNY"}`))
	lowerWallet := insertAccount(balanceSnapshot("ok", now.Add(-5*time.Minute), `{"remaining":3700,"unit":"CNY"}`))
	stale := insertAccount(balanceSnapshot("ok", now.Add(-3*time.Hour), `{"remaining":999,"unit":"CNY"}`))
	failed := insertAccount(balanceSnapshot("failed", now.Add(-5*time.Minute), `{"remaining":1,"unit":"CNY"}`))

	provider, channelID := createProvider(service.MatureProviderAuthModeKeyProbe)
	for _, id := range []int64{newerWallet, lowerWallet, stale, failed} {
		bind(id, channelID)
	}

	derived, err := repo.RefreshKeyProbeProviderBalance(ctx, provider.ID, provider.Revision)
	require.NoError(t, err)
	require.Equal(t, "connected", derived.Status)
	require.NotNil(t, derived.Metrics.Balance, "divergent sub-wallets must resolve to the lowest fresh reading")
	require.InDelta(t, 3700, *derived.Metrics.Balance, 1e-9)
	require.Equal(t, "CNY", derived.Metrics.Currency)
	require.NotNil(t, derived.ObservedAt)
	require.WithinDuration(t, now.Add(-5*time.Minute), *derived.ObservedAt, 2*time.Second)
	require.Empty(t, derived.LastError)

	links, err := repo.ListProviderProfitLinks(ctx, 1, 100)
	require.NoError(t, err)
	var linkRevision int64
	for _, item := range links.Items {
		if item.ProviderID == provider.ID {
			linkRevision = item.Revision
			// The profit projection identifies key_probe providers via
			// auth_mode; the balance value itself stays on the provider
			// record (asserted above) and out of this projection.
			require.Equal(t, service.MatureProviderAuthModeKeyProbe, item.AuthMode)
			encoded, err := json.Marshal(item)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "balance")
			require.NotContains(t, string(encoded), "probe_source")
			require.Nil(t, item.Metrics.TodaySpend)
			require.Nil(t, item.Metrics.TotalSpend)
		}
	}
	require.Positive(t, linkRevision, "key_probe provider must appear in the profit provider list")

	_, err = repo.RefreshKeyProbeProviderBalance(ctx, provider.ID, provider.Revision)
	require.ErrorIs(t, err, service.ErrMatureProviderConflict, "a stale revision must not overwrite a newer derivation")

	accounts := &accountRepository{sql: integrationDB}
	ops, err := accounts.ReadAccountOpsProviders(ctx, []int64{provider.ID})
	require.NoError(t, err)
	require.Len(t, ops, 1)
	require.Equal(t, service.MatureProviderAuthModeKeyProbe, ops[0].AuthMode)
	require.Equal(t, derived.Metrics, ops[0].Metrics)
	_, err = integrationDB.ExecContext(ctx, `UPDATE accounts SET deleted_at=now() WHERE id=$1`, lowerWallet)
	require.NoError(t, err)
	ops, err = accounts.ReadAccountOpsProviders(ctx, []int64{provider.ID})
	require.NoError(t, err)
	require.Len(t, ops, 1)
	require.Nil(t, ops[0].Metrics.Balance)
	require.Equal(t, "unknown", ops[0].Status)
	page, err := repo.ListMatureProviders(ctx, provider.Name, "unknown", 1, 10)
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)
	require.Len(t, page.Items, 1)
	require.Nil(t, page.Items[0].Metrics.Balance)
	derived, err = repo.RefreshKeyProbeProviderBalance(ctx, provider.ID, derived.Revision)
	require.NoError(t, err)
	require.NotNil(t, derived.Metrics.Balance)
	require.Equal(t, 11000.0, *derived.Metrics.Balance)
	_, err = repo.WithMatureProviderSession(ctx, provider.ID, derived.Revision, func(context.Context, *service.MatureProvider, string) (service.ProviderSessionUpdate, error) {
		t.Fatal("entered console session")
		return service.ProviderSessionUpdate{}, nil
	})
	require.ErrorIs(t, err, service.ErrMatureProviderValidation)

	var other int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO upstream_channels(code,name) VALUES($1,$2) RETURNING id`, "relink-"+suffix, "relink-"+suffix).Scan(&other))
	channels = append(channels, other)
	_, err = repo.SetProviderProfitLink(ctx, provider.ID, service.ProviderProfitLinkMutation{Revision: linkRevision, ChannelID: other, Confirm: true})
	require.NoError(t, err)
	changed, err := repo.GetMatureProvider(ctx, provider.ID)
	require.NoError(t, err)
	require.Equal(t, "unknown", changed.Status)
	require.Nil(t, changed.Metrics.Balance)
	require.Empty(t, changed.Metrics.Currency)
	require.Nil(t, changed.ObservedAt)
	_, err = repo.RefreshKeyProbeProviderBalance(ctx, provider.ID, derived.Revision)
	require.ErrorIs(t, err, service.ErrMatureProviderConflict)

	// A linked channel with no member snapshots at all: balance stays unknown.
	empty, _ := createProvider(service.MatureProviderAuthModeKeyProbe)
	derived, err = repo.RefreshKeyProbeProviderBalance(ctx, empty.ID, empty.Revision)
	require.NoError(t, err)
	require.Equal(t, "unknown", derived.Status)
	require.Nil(t, derived.Metrics.Balance)
	require.Nil(t, derived.ObservedAt)
	require.Equal(t, service.KeyProbeBalanceNoSnapshot, derived.LastError)

	// Token-mode providers must not enter the derivation path.
	tokenProvider, _ := createProvider("token")
	_, err = repo.RefreshKeyProbeProviderBalance(ctx, tokenProvider.ID, tokenProvider.Revision)
	require.ErrorIs(t, err, service.ErrMatureProviderValidation)
}
