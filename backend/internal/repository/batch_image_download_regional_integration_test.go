//go:build integration

package repository

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBatchImageDownloadRegionalAuxiliaryLifecycle(t *testing.T) {
	for _, denied := range []bool{false, true} {
		name := "held-through-provider-close"
		if denied {
			name = "denied-before-provider"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			cache := userLiveLoadRegionalCache(t, false)
			accountID := newUserLiveLoadAccount(t, 0)
			account := &service.Account{ID: accountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true}
			if denied {
				_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET schedulable=false WHERE id=$1`, accountID)
				require.NoError(t, err)
			}

			provider := &regionalBatchImageDownloadProvider{t: t, accountID: accountID}
			batchID, err := service.NewBatchImageID()
			require.NoError(t, err)
			apiKeyID := int64(2001)
			repo := NewBatchImageRepository(integrationDB)
			_, err = repo.CreateBatchImageJob(ctx, service.CreateBatchImageJobParams{
				BatchID: batchID, UserID: 1001, APIKeyID: &apiKeyID, AccountID: &accountID,
				Provider: provider.Name(), Model: "image-test", Status: service.BatchImageJobStatusCompleted,
				RouteFingerprint: provider.RouteFingerprint(account), ItemCount: 1, SuccessCount: 1,
			})
			require.NoError(t, err)
			t.Cleanup(func() {
				_, cleanupErr := integrationDB.ExecContext(context.Background(), `DELETE FROM batch_image_jobs WHERE batch_id=$1`, batchID)
				require.NoError(t, cleanupErr)
			})
			_, err = repo.CreateBatchImageItem(ctx, service.CreateBatchImageItemParams{
				JobID: batchID, CustomID: "cover", Status: service.BatchImageItemStatusSuccess, ImageCount: 1,
			})
			require.NoError(t, err)

			concurrency := service.NewConcurrencyService(cache)
			defer concurrency.StopAPIKeyQueue()
			download := &service.BatchImageDownloadService{
				Repo: repo, ProviderRegistry: service.NewBatchImageProviderRegistry(provider),
				AccountResolver:    &regionalBatchImageDownloadAccountResolver{account: account},
				ConcurrencyService: concurrency,
			}
			stream, err := download.OpenItemContent(ctx, service.BatchImageOwner{UserID: 1001, APIKeyID: apiKeyID}, batchID, "cover", 0)
			if denied {
				require.Nil(t, stream)
				require.ErrorIs(t, err, service.ErrBatchImageRouteUnavailable)
				require.Zero(t, provider.openCalls)
				require.Zero(t, regionalBatchImageAuxiliaryRequestCount(t, accountID))
				return
			}

			require.NoError(t, err)
			content, err := io.ReadAll(stream.Reader)
			require.NoError(t, err)
			require.Equal(t, []byte("first"), content)
			require.NoError(t, stream.Reader.Close())
			require.Equal(t, 1, provider.openCalls)
			require.True(t, provider.trackedAtOpen)
			require.True(t, provider.trackedAtRead)
			require.True(t, provider.trackedAtClose)
			require.Zero(t, regionalBatchImageAuxiliaryRequestCount(t, accountID))
		})
	}
}

func regionalBatchImageAuxiliaryRequestCount(t *testing.T, accountID int64) int {
	t.Helper()
	var count int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `
SELECT COUNT(*) FROM regional_unlimited_account_requests
WHERE account_id=$1 AND request_id LIKE $2`, accountID, service.AuxiliaryAccountRequestPrefix+"%").Scan(&count))
	return count
}

type regionalBatchImageDownloadAccountResolver struct {
	account *service.Account
}

func (r *regionalBatchImageDownloadAccountResolver) ResolveBatchImageAccount(context.Context, int64) (*service.Account, error) {
	return r.account, nil
}

type regionalBatchImageDownloadProvider struct {
	t              *testing.T
	accountID      int64
	openCalls      int
	trackedAtOpen  bool
	trackedAtRead  bool
	trackedAtClose bool
}

func (*regionalBatchImageDownloadProvider) Name() string { return service.BatchImageProviderGeminiAPI }

func (*regionalBatchImageDownloadProvider) RouteFingerprint(*service.Account) string {
	return "regional-batch-image-route"
}

func (p *regionalBatchImageDownloadProvider) SupportsAccount(account *service.Account) bool {
	return account != nil && account.ID == p.accountID
}

func (*regionalBatchImageDownloadProvider) Submit(context.Context, *service.BatchImageJob, *service.Account, service.BatchImageInput) (*service.BatchProviderJob, error) {
	return nil, errors.New("unexpected batch image submit")
}

func (*regionalBatchImageDownloadProvider) Get(context.Context, *service.BatchImageJob, *service.Account) (*service.BatchProviderStatus, error) {
	return nil, errors.New("unexpected batch image status lookup")
}

func (*regionalBatchImageDownloadProvider) Cancel(context.Context, *service.BatchImageJob, *service.Account) error {
	return errors.New("unexpected batch image cancel")
}

func (*regionalBatchImageDownloadProvider) Cleanup(context.Context, *service.BatchImageJob, *service.Account, service.CleanupTarget) error {
	return errors.New("unexpected batch image cleanup")
}

func (p *regionalBatchImageDownloadProvider) OpenResult(_ context.Context, _ *service.BatchImageJob, _ *service.Account) (io.ReadCloser, string, error) {
	p.openCalls++
	p.trackedAtOpen = regionalBatchImageAuxiliaryRequestCount(p.t, p.accountID) > 0
	return &regionalBatchImageDownloadBody{Reader: strings.NewReader(`{"key":"cover","response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"Zmlyc3Q="}}]}}]}}` + "\n"),
		onRead:  func() { p.trackedAtRead = regionalBatchImageAuxiliaryRequestCount(p.t, p.accountID) > 0 },
		onClose: func() { p.trackedAtClose = regionalBatchImageAuxiliaryRequestCount(p.t, p.accountID) > 0 }}, "application/jsonl", nil
}

type regionalBatchImageDownloadBody struct {
	io.Reader
	onRead  func()
	onClose func()
}

func (b *regionalBatchImageDownloadBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.onRead()
	return n, err
}

func (b *regionalBatchImageDownloadBody) Close() error {
	b.onClose()
	return nil
}
