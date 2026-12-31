package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type sessionLimitReleaseCacheStub struct {
	SessionLimitCache
	unregistered map[int64][]string
	err          error
}

func newSessionLimitReleaseCacheStub() *sessionLimitReleaseCacheStub {
	return &sessionLimitReleaseCacheStub{unregistered: make(map[int64][]string)}
}

func (s *sessionLimitReleaseCacheStub) RegisterSession(_ context.Context, accountID int64, sessionUUID string, _ int, _ time.Duration) (bool, SessionFinalizer, error) {
	return true, func(ctx context.Context, served bool) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !served && s.err == nil {
			s.unregistered[accountID] = append(s.unregistered[accountID], sessionUUID)
		}
		return s.err
	}, nil
}

func registerTestAttempt(t *testing.T, svc *GatewayService, acc *Account, session string) *AccountSelectionResult {
	t.Helper()
	r := &AccountSelectionResult{Account: acc}
	require.True(t, svc.checkAndRegisterSession(t.Context(), r, session))
	return r
}

func newSessionLimitTestAccount() *Account {
	return &Account{
		ID:       42,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"max_sessions": 1},
	}
}

// TestFinishSession_ReleasesRegisteredSlot 验证：
// 对启用会话限制的 Anthropic OAuth 账号，FinishSession 必须立即移除
// 该账号上注册的会话（不等待空闲超时）。
func TestFinishSession_ReleasesRegisteredSlot(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	acc := newSessionLimitTestAccount()

	attempt := registerTestAttempt(t, svc, acc, "session-hash-1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	attempt.FinishSession(ctx, false)

	require.Equal(t, []string{"session-hash-1"}, cache.unregistered[42],
		"应立即移除注册的会话槽")
}

// TestFinishSession_NoOpForInapplicableAccounts 验证：
// - 非 Anthropic OAuth/SetupToken 账号
// - 未启用 max_sessions 的账号
// - 空 sessionID
// 以上场景均为 no-op，不得触发清理。
func TestFinishSession_NoOpForInapplicableAccounts(t *testing.T) {
	apiKeyAcc := &Account{
		ID:       43,
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{"max_sessions": 1},
	}
	noLimitAcc := &Account{
		ID:       44,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
	}
	enabledAcc := newSessionLimitTestAccount()

	cases := []struct {
		name      string
		account   *Account
		sessionID string
	}{
		{"api_key_account", apiKeyAcc, "session-hash"},
		{"max_sessions_disabled", noLimitAcc, "session-hash"},
		{"empty_session_id", enabledAcc, ""},
		{"nil_account", nil, "session-hash"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := newSessionLimitReleaseCacheStub()
			svc := &GatewayService{sessionLimitCache: cache}
			registerTestAttempt(t, svc, tc.account, tc.sessionID).FinishSession(t.Context(), false)
			require.Empty(t, cache.unregistered, "不适用账号不应触发释放")
		})
	}
}

// TestFinishSession_NilCacheAndErrorTolerance 验证：
// sessionLimitCache 不可用时 no-op；清理返回错误时不 panic（仅记录日志）。
func TestFinishSession_NilCacheAndErrorTolerance(t *testing.T) {
	// nil cache：no-op
	svc := &GatewayService{}
	registerTestAttempt(t, svc, newSessionLimitTestAccount(), "session-hash").FinishSession(t.Context(), false)

	// 底层错误：不 panic
	cache := &sessionLimitReleaseCacheStub{err: errors.New("redis down")}
	svc = &GatewayService{sessionLimitCache: cache}
	registerTestAttempt(t, svc, newSessionLimitTestAccount(), "session-hash").FinishSession(t.Context(), false)
}

// TestFinishSession_Idempotent 验证释放操作幂等，可安全重复调用
// （failover 链上按次释放 + defer 兜底可能对同一账号重复释放）。
func TestFinishSession_Idempotent(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	acc := newSessionLimitTestAccount()

	attempt := registerTestAttempt(t, svc, acc, "session-hash")
	attempt.FinishSession(t.Context(), false)
	attempt.FinishSession(t.Context(), false)
	require.Len(t, cache.unregistered[42], 1)

	served := registerTestAttempt(t, svc, acc, "served")
	served.FinishSession(t.Context(), true)
	served.FinishSession(t.Context(), false)
	require.Equal(t, []string{"session-hash"}, cache.unregistered[42])
}
