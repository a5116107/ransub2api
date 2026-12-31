package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type aiOpsAdmissionRepo struct {
	turnAdmissionRepo
	paused     bool
	streamOnly bool
	errAI      error
}

func (r *aiOpsAdmissionRepo) AIOpsRuntime(context.Context, []int64) (map[int64]AIOpsRuntime, error) {
	if r.errAI != nil {
		return nil, r.errAI
	}
	return map[int64]AIOpsRuntime{r.account.ID: {Paused: r.paused, StreamOnly: r.streamOnly, Concurrency: r.account.Concurrency}}, nil
}

func (r *aiOpsAdmissionRepo) PerformancePaused(context.Context, []int64) (map[int64]bool, error) {
	return nil, nil
}

func TestStreamOnlyUngatedAdmission(t *testing.T) {
	a := ticketTestAccount(902)
	a.Platform = PlatformAnthropic
	repo := &aiOpsAdmissionRepo{turnAdmissionRepo: turnAdmissionRepo{account: a}, streamOnly: true}
	c := &ConcurrencyService{performancePauses: repo}
	ctx := WithRequestStreamMode(t.Context(), RequestStreamModeNonStream)
	slot, err := c.AcquireAccountSlot(ctx, a.ID, 0)
	require.True(t, IsStreamOnlyChange(err))
	require.Nil(t, slot)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", nil)
	_, err = guardGatewayUpstreamRequest(req, a, repo, nil)
	require.True(t, IsOpenAITurnAdmissionError(err))
	publisher := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleFull, RegionalSchedulerFile: "publisher-config"}}
	_, err = guardGatewayUpstreamRequest(req, a, repo, publisher)
	require.True(t, IsOpenAITurnAdmissionError(err))
	_, err = guardGatewayUpstreamRequest(req.WithContext(WithRequestStreamMode(ctx, RequestStreamModeStream)), a, repo, nil)
	require.NoError(t, err)
	repo.streamOnly = false
	_, err = guardGatewayUpstreamRequest(req, a, repo, nil)
	require.NoError(t, err)
	repo.errAI = errors.New("offline")
	_, err = guardGatewayUpstreamRequest(req, a, repo, nil)
	require.True(t, IsOpenAITurnAdmissionError(err))
}

func TestAIOpsPauseIsCheckedAfterAdmissionCacheSelection(t *testing.T) {
	a := ticketTestAccount(901)
	r := &aiOpsAdmissionRepo{turnAdmissionRepo: turnAdmissionRepo{account: a}}
	cfg := &config.Config{}
	cfg.Gateway.Scheduling.OpenAITurnAdmissionCacheTTLSeconds = 300
	s := &OpenAIGatewayService{accountRepo: r, cfg: cfg}
	_, err := s.latestOpenAITurnAccountForGroup(context.Background(), a, 0, false)
	require.NoError(t, err)
	r.paused = true
	_, err = s.latestOpenAITurnAccountForGroup(context.Background(), a, 0, false)
	require.Error(t, err)
	r.paused = false
	r.streamOnly = true
	non := WithRequestStreamMode(t.Context(), RequestStreamModeNonStream)
	_, err = s.latestOpenAITurnAccountForGroup(non, a, 0, false)
	require.Error(t, err)
	_, err = s.latestOpenAITurnAccountForGroup(WithRequestStreamMode(t.Context(), RequestStreamModeStream), a, 0, false)
	require.NoError(t, err)
	r.streamOnly = false
	_, err = s.latestOpenAITurnAccountForGroup(non, a, 0, false)
	require.NoError(t, err)
	r.errAI = errors.New("unavailable")
	_, err = s.latestOpenAITurnAccountForGroup(context.Background(), a, 0, false)
	require.Error(t, err)
	require.Equal(t, 1, r.reads, "runtime control must be checked even on a cache hit")
}

func TestAIOpsHostGateRequiresExplicitFullDeployment(t *testing.T) {
	s := &OpsService{}
	t.Setenv("SUB2API_AI_OPS_CONTROL_ENABLED", "false")
	require.False(t, s.AIOpsControlEnabled())
	t.Setenv("SUB2API_AI_OPS_CONTROL_ENABLED", "true")
	require.True(t, s.AIOpsControlEnabled())
	s.cfg = &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
	require.False(t, s.AIOpsControlEnabled())
	s.cfg.Runtime.Role = config.RuntimeRoleFull
	s.cfg.Runtime.RegionalSchedulerFile = "/isolated/snapshot"
	require.False(t, s.AIOpsControlEnabled())
}
