//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type selectionObservationSettings struct {
	service.SettingRepository
	mu  sync.Mutex
	raw string
}

func (r *selectionObservationSettings) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key == "priority_scheduling_v1" {
		return r.raw, nil
	}
	return "", service.ErrSettingNotFound
}
func (r *selectionObservationSettings) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if key != "priority_scheduling_v1" {
		return service.ErrSettingNotFound
	}
	r.raw = value
	return nil
}
func (r *selectionObservationSettings) GetValues(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

type selectionObservationAccounts struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *selectionObservationAccounts) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for _, a := range r.accounts {
		if a.ID == id {
			return &a, nil
		}
	}
	return nil, errors.New("fixture account absent")
}
func (r *selectionObservationAccounts) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]service.Account, error) {
	return slices.Clone(r.accounts), nil
}

type selectionObservationSlots struct {
	testutil.StubConcurrencyCache
	mu       sync.Mutex
	attempts []int64
	releases int
}

func (r *selectionObservationSlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts = append(r.attempts, id)
	return id == 102, nil
}
func (r *selectionObservationSlots) ReleaseAccountSlot(context.Context, int64, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releases++
	return nil
}

func TestPrioritySelectionObservationNativeSchedulerToAdminHTTP(t *testing.T) {
	cfg := service.DefaultPrioritySchedulingConfig()
	cfg.Enabled = true
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	accounts := &selectionObservationAccounts{}
	for _, id := range []int64{101, 102} {
		accounts.accounts = append(accounts.accounts, service.Account{ID: id, Name: "fixture-account", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: int(id), GroupIDs: []int64{7}, Credentials: map[string]any{"api_key": "never-serialize-this-fixture-key", "base_url": "https://fixture.invalid"}})
	}
	settings := service.NewSettingService(&selectionObservationSettings{raw: string(raw)}, nil)
	// Use the real administrator save path to activate the policy cache. A cold
	// background refresh intentionally keeps routing on the legacy path.
	require.NoError(t, settings.SavePrioritySchedulingConfig(t.Context(), &cfg))
	slots := &selectionObservationSlots{}
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, nil, nil, &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}, nil, service.NewConcurrencyService(slots), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, settings, nil)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
	h := &AccountHandler{openAIGatewayService: gateway}
	router := gin.New()
	router.GET("/admin/priority-scheduling/snapshot", h.PrioritySchedulingSnapshot)
	read := func() gjson.Result {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/priority-scheduling/snapshot?selection_observation=forged", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotContains(t, rec.Body.String(), "never-serialize")
		require.NotContains(t, rec.Body.String(), "fixture.invalid")
		return gjson.Parse(rec.Body.String()).Get("data.snapshot")
	}
	require.Equal(t, gjson.Null, read().Type, "a GET must preserve the original null snapshot before real scheduling")
	group := int64(7)
	selection, _, err := gateway.SelectAccountWithScheduler(t.Context(), &group, "", "public-observation-session", "gpt-fixture", nil, service.OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.True(t, selection.Acquired)
	require.EqualValues(t, 102, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	first := read()
	observation := first.Get("selection_observation")
	require.True(t, observation.Exists())
	require.Equal(t, "observed", observation.Get("state").String())
	require.Equal(t, "native_selection_order", observation.Get("source").String())
	require.False(t, observation.Get("dispatchable").Bool())
	require.Equal(t, first.Get("at").String(), observation.Get("observed_at").String())
	require.EqualValues(t, 101, observation.Get("candidates.0.account_id").Int())
	require.EqualValues(t, 102, observation.Get("candidates.1.account_id").Int())
	require.Equal(t, "primary_candidate", observation.Get("candidates.0.role").String())
	require.Equal(t, "standby_candidate", observation.Get("candidates.1.role").String())
	second := read()
	require.Equal(t, observation.Raw, second.Get("selection_observation").Raw, "reading is not a new scheduling observation")
	slots.mu.Lock()
	defer slots.mu.Unlock()
	require.Equal(t, []int64{101, 102}, slots.attempts)
	require.Equal(t, 1, slots.releases, "reading the admin snapshot must not acquire any additional slot")
}
