//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type walletCooldownRepo struct {
	openAIAuthPolicyAccountRepo
	until  time.Time
	reason string
}

func (r *walletCooldownRepo) SetTempUnschedulable(_ context.Context, _ int64, until time.Time, reason string) error {
	r.tempCalls++
	r.until = until
	r.reason = reason
	return nil
}

func TestOpenAIWallet403(t *testing.T) {
	for _, pool := range []bool{true, false} {
		account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"pool_mode": pool}}
		repo := &walletCooldownRepo{}
		svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		body := []byte(`{"error":{"message":"Insufficient account balance"}}`)
		require.True(t, shouldFailoverOpenAIPassthroughResponse(account, 403, body))
		require.True(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, 403, nil, body))
		require.Equal(t, 1, repo.tempCalls)
		require.WithinDuration(t, time.Now().Add(10*time.Minute), repo.until, 5*time.Second)
		require.Equal(t, "openai_wallet_exhausted", repo.reason)
		require.Zero(t, repo.setErrorCalls)
		failure := svc.newOpenAIHTTPAccountFailoverError(account, 403, nil, body, "", false, true)
		require.False(t, failure.RetryableOnSameAccount)
		require.Equal(t, OpenAIWalletExhaustedReason, failure.Reason)
	}
}

func TestOpenAIWallet403ReplayBoundary(t *testing.T) {
	key := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	request := &openAIAgentRecoveryRequest{disableOwnerBinding: true}
	ctx := context.WithValue(context.Background(), openAIAgentRecoveryContextKey{}, request)
	body := []byte(`{"error":{"message":"insufficient balance"}}`)
	require.True(t, openAIAgentQuotaFailoverAllowed(ctx, key, 403, body))
	require.False(t, openAIAgentQuotaFailoverAllowed(ctx, key, 400, body))
	require.False(t, openAIAgentQuotaFailoverAllowed(ctx, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, 403, body))
	for _, negative := range []string{
		`{"error":{"message":"permission denied"}}`,
		`{"error":{"message":"insufficient balance","type":"content_policy_violation"}}`,
		`{"error":{"message":"insufficient balance"},"message":"permission denied"}`,
		`{"error":{"message":"insufficient balance","usage":{"total_tokens":10}}}`,
		`{"message":"insufficient balance","request":{"input":"hello"}}`,
		`{"error":{"message":"insufficient balance"},"detail":"` + strings.Repeat("x", 32*1024) + `"}`,

		`{"error":{"message":"insufficient balance","code":"account_disabled"}}`,
		`{"error":{"message":"insufficient balance"},"status":"completed"}`,
		`{"error":{"message":"insufficient balance for image generation"}}`,
		`{"input":{"message":"insufficient balance"}}`,
		`{"error":{"message":"insufficient balance"},"usage":{}}`,
		`{"error":{"message":"insufficient balance"},"error":"forbidden"}`,
		`{"error":{"message":"insufficient balance"}`,
		`<html>insufficient balance</html>`,
	} {
		require.False(t, openAIAgentQuotaFailoverAllowed(ctx, key, 403, []byte(negative)), negative)
	}
	request.previousResponseID = "resp_owned"
	require.False(t, openAIAgentQuotaFailoverAllowed(ctx, key, 403, body))
}

func TestOpenAIWallet403IncompleteRead(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	svc := &OpenAIGatewayService{}
	raw := `{"error":{"message":"insufficient balance"}}`
	body, complete := svc.readUpstreamErrorBodyWithIntegrity(&http.Response{Body: io.NopCloser(quotaBodyErrorReader{strings.NewReader(raw)})})
	require.False(t, complete)
	require.True(t, isOpenAIWallet403(account, 403, body))
	resp := &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(quotaBodyErrorReader{strings.NewReader(raw)})}
	guarded, _, complete := svc.readOpenAIUpstreamErrorWithCompleteness(account, resp)
	require.False(t, complete)
	require.Equal(t, guarded, svc.readUpstreamErrorBody(resp))
	require.False(t, isOpenAIWallet403(account, 403, guarded))
	require.False(t, shouldFailoverOpenAIPassthroughResponse(account, 403, guarded))
}

func TestOpenAIWallet403OperatorCooldown(t *testing.T) {
	body := []byte(`{"error":{"message":"Insufficient balance"}}`)
	repo := &walletCooldownRepo{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"custom_error_codes_enabled": true,
		"custom_error_codes":         []any{float64(http.StatusNotFound)},
	}}
	require.False(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusForbidden, nil, body))
	require.Zero(t, repo.tempCalls)
	account.Credentials = map[string]any{
		"pool_mode":                  true,
		"temp_unschedulable_enabled": true,
		"temp_unschedulable_rules": []any{map[string]any{
			"scope": "account", "error_code": float64(http.StatusForbidden),
			"keywords": []any{"Insufficient balance"}, "duration_minutes": float64(3),
		}},
	}
	require.True(t, svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusForbidden, nil, body))
	require.Equal(t, 1, repo.tempCalls)
	require.WithinDuration(t, time.Now().Add(3*time.Minute), repo.until, 5*time.Second)
	require.Zero(t, repo.setErrorCalls)
}
