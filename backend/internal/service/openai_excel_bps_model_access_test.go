package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

const bpsAccessFixture = `{"allowed":true,"model_catalog":{"restricted_models":["gpt-6-astra"],"models":[{"id":"gpt-6-astra"},{"id":"gpt-7-new","label":"New model","efforts":[{"value":"none"},{"value":"medium"},{"value":"high"},{"value":"high"}]},{"id":"gpt-hidden","model_picker_enabled":false},{"id":"gpt-policy-hidden","policy":{"state":"disabled"}}]}}`

func TestExcelBPSAccessCatalogFiltersPermissionsAndKeepsNewModels(t *testing.T) {
	body, err := excelBPSAccessModelsBody([]byte(bpsAccessFixture))
	require.NoError(t, err)
	require.Contains(t, string(body), `"id":"gpt-7-new"`)
	require.Contains(t, string(body), `"display_name":"New model"`)
	require.Contains(t, string(body), `"reasoning_efforts":["medium","high"]`)
	for _, id := range []string{"gpt-6-astra", "gpt-hidden", "gpt-policy-hidden"} {
		require.NotContains(t, string(body), id)
	}
	denied, err := excelBPSAccessModelsBody([]byte(`{"allowed":false}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"object":"list","data":[]}`, string(denied))
	for _, raw := range []string{`{}`, `{"allowed":true}`, `{"allowed":true,"model_catalog":{"models":null}}`, `{"allowed":"true"}`} {
		_, err := excelBPSAccessModelsBody([]byte(raw))
		require.Error(t, err)
	}
}

func TestExcelBPSAccessSharedRefreshSurvivesWaiterCancellation(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	svc := openAIClientToolsTestService(nil)
	tracker := &auxiliaryRequestTestCache{}
	svc.concurrencyService = &ConcurrencyService{cache: tracker}
	svc.httpUpstream = &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return ordinaryModelsUpstreamResponse(bpsAccessFixture), nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := svc.FetchExcelBPSModelsList(ctx, excelAccount()); first <- err }()
	<-started
	second := make(chan error, 1)
	go func() { _, err := svc.FetchExcelBPSModelsList(context.Background(), excelAccount()); second <- err }()
	cancel()
	require.ErrorIs(t, <-first, context.Canceled)
	require.NotEmpty(t, tracker.active)
	close(release)
	require.NoError(t, <-second)
	require.Equal(t, 1, tracker.claims)
	require.Equal(t, 1, tracker.releases)
	require.Empty(t, tracker.active)
	require.EqualValues(t, 1, calls.Load())
	_, err := svc.FetchExcelBPSModelsList(ctx, excelAccount())
	require.ErrorIs(t, err, context.Canceled)
}

func TestExcelBPSAccessCacheCredentialIsolationExpiryAndErrors(t *testing.T) {
	var calls atomic.Int32
	reject := false
	upstream := &codexModelsHTTPUpstreamStub{do: func(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
		calls.Add(1)
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "/basispoints/api/responses/access", req.URL.Path)
		require.Equal(t, "true", req.URL.Query().Get("include_models"))
		require.Equal(t, "chatgpt", req.Header.Get("X-Basispoints-Auth-Mode"))
		require.Contains(t, req.Header.Get("Authorization"), "Bearer ")
		require.EqualValues(t, 300, accountID)
		if reject {
			response := ordinaryModelsUpstreamResponse(`{"error":"SYNTHETIC_SECRET"}`)
			response.StatusCode = 403
			return response, nil
		}
		return ordinaryModelsUpstreamResponse(bpsAccessFixture), nil
	}}
	svc := openAIClientToolsTestService(nil)
	svc.httpUpstream = upstream
	account := excelAccount()
	first, err := svc.FetchExcelBPSModelsList(context.Background(), account)
	require.NoError(t, err)
	first.Body[0] = '!'
	second, err := svc.FetchExcelBPSModelsList(context.Background(), account)
	require.NoError(t, err)
	require.True(t, json.Valid(second.Body))
	require.EqualValues(t, 1, calls.Load())
	account.Credentials["access_token"] = "rotated-synthetic-token"
	_, err = svc.FetchExcelBPSModelsList(context.Background(), account)
	require.NoError(t, err)
	require.EqualValues(t, 2, calls.Load())
	svc.excelBPSModelsCache.mu.Lock()
	for k, v := range svc.excelBPSModelsCache.entries {
		v.expiresAt = time.Now().Add(-time.Second)
		svc.excelBPSModelsCache.entries[k] = v
	}
	svc.excelBPSModelsCache.mu.Unlock()
	reject = true
	for range 2 {
		_, err = svc.FetchExcelBPSModelsList(context.Background(), account)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "SYNTHETIC_SECRET")
	}
	require.EqualValues(t, 4, calls.Load(), "rejections must not serve stale grants or be cached as permission")
	require.True(t, account.IsExcelBPSEnabled(), "catalog rejection must not disable business routes")
}

func TestExcelBPSDiscoveryProducesCodexEffortsAndMappedPicker(t *testing.T) {
	svc := openAIClientToolsTestService(nil)
	svc.httpUpstream = &codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) {
		return ordinaryModelsUpstreamResponse(bpsAccessFixture), nil
	}}
	account := excelAccount()
	account.Extra["openai_passthrough"] = false
	account.Credentials["model_mapping"] = map[string]any{"public-new": "gpt-7-new"}
	manifest, err := svc.FetchCodexModelsManifest(context.Background(), account, "", "")
	require.NoError(t, err)
	require.Contains(t, string(manifest.Body), `"effort":"medium"`)
	require.Contains(t, string(manifest.Body), `"multi_agent_version":null`)
	notModified, err := svc.FetchCodexModelsManifest(context.Background(), account, "", manifest.ETag)
	require.NoError(t, err)
	require.True(t, notModified.NotModified)
	picker := &AccountTestService{openaiGatewayService: svc}
	models, err := picker.FetchOpenAIAccountModels(context.Background(), account)
	require.NoError(t, err)
	var found bool
	for _, m := range models {
		if m.ID == "public-new" {
			found = true
			require.Equal(t, []string{"medium", "high"}, m.ReasoningEfforts)
		}
		require.NotEqual(t, "gpt-6-astra", m.ID)
	}
	require.True(t, found)
}

func TestExcelBPSMixedRoutesAndAliasesUseTheirOwnCatalog(t *testing.T) {
	account := excelAccount()
	account.Extra["openai_passthrough"] = false
	account.Extra["openai_excel_bps_models"] = []string{"gpt-7-new"}
	body, err := mergeExcelBPSAccountModels([]byte(`{"data":[{"id":"gpt-native"},{"id":"gpt-7-new"}]}`), []byte(`{"data":[{"id":"gpt-7-new","reasoning_efforts":["medium"]},{"id":"gpt-other"}]}`), account)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(body), `"id":"gpt-7-new"`))
	require.Contains(t, string(body), "gpt-native")
	require.NotContains(t, string(body), "gpt-other")
	account.Credentials["model_mapping"] = map[string]any{"public-new": "gpt-7-new", "native-alias": "gpt-native"}
	projected, err := projectAccountModelsBody(body, account, &Group{ID: 1, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"public-new"}}}, false)
	require.NoError(t, err)
	require.Contains(t, string(projected), "public-new")
	// Group listing policy is enforced at the existing group merge boundary.
	require.Contains(t, string(projected), "reasoning_efforts")
}

func TestExcelBPSAccessRegionalRefreshOnlyWhenRequired(t *testing.T) {
	reauth, reader, repo, _, _ := newExcelReauthTestService(t)
	defer reauth.oauth.Stop()
	account := reader.account
	account.Extra = map[string]any{"openai_excel_bps": true}
	fresh := excelTestCredentials("ready", time.Now().Add(time.Hour))
	storeExcelTestCredentials(t, reauth, repo, fresh)
	client := &excelRefreshTestClient{credentials: excelTestCredentials("renewed", time.Now().Add(time.Hour))}
	reauth.oauth.oauthClient = client
	tracker := &auxiliaryRequestTestCache{}
	calls := 0
	s := newCodexModelsAPIKeyTestService(&codexModelsHTTPUpstreamStub{do: func(*http.Request, string, int64, int) (*http.Response, error) {
		calls++
		require.NotEmpty(t, tracker.active)
		return ordinaryModelsUpstreamResponse(bpsAccessFixture), nil
	}})
	s.excelOAuthReauth = reauth
	s.concurrencyService = &ConcurrencyService{cache: tracker}
	ctx, cancel := WithAPIKeyAdmissionOwner(t.Context())
	defer cancel()
	_, err := s.FetchExcelBPSModelsList(ctx, account)
	require.NoError(t, err)
	tracker.deny = true
	_, err = s.FetchExcelBPSModelsList(ctx, account)
	require.NoError(t, err, "ready grant and fresh catalog need no admission")
	require.Equal(t, 1, tracker.claims)
	require.Equal(t, 1, tracker.releases)
	storeExcelTestCredentials(t, reauth, repo, excelTestCredentials("expired", time.Now().Add(-time.Hour)))
	_, err = s.FetchExcelBPSModelsList(ctx, account)
	require.Error(t, err)
	require.True(t, IsRetryableCodexModelsManifestError(err))
	require.Zero(t, client.calls)
	require.Equal(t, 1, calls)
	tracker.deny = false
	_, err = s.FetchExcelBPSModelsList(ctx, account)
	require.NoError(t, err)
	require.Equal(t, 1, client.calls)
	require.Equal(t, 2, calls)
	require.Equal(t, 4, tracker.claims)
	require.Equal(t, 3, tracker.releases)
	require.Empty(t, tracker.active)
}

func TestExcelBPSManagedDiscoveryDeniedBeforeRefreshIntent(t *testing.T) {
	reauth, repo := connectionTypeService(AccountTypeOAuth)
	base, _, _, _, oldClient, _ := newReauthTestService("acct-1")
	defer base.oauth.Stop()
	client := &remainingMaintenanceClient{reauthTestOAuthClient: oldClient}
	reauth.oauth = base.oauth
	reauth.oauth.oauthClient = client
	conn := &OpenAIAuthConnection{ID: "c910c45b-79a0-4367-a1dc-60e12210e199", AccountID: 42, Kind: "bps", Status: "active",
		Revision: 1, ClientID: openai.ExcelClientID, Subject: "subscriber", IdentityVerified: true, RefreshState: "idle", Capabilities: []string{"responses"}}
	require.NoError(t, reauth.encryptConnectionCredentials(conn, map[string]any{"client_id": conn.ClientID, "access_token": "old", "refresh_token": "saved", "expires_at": "0"}))
	repo.rows, repo.managed = []*OpenAIAuthConnection{conn}, true
	reauth.repo = &remainingMaintenanceConnectionRepo{connectionTypeRepo: repo}
	account := &Account{ID: conn.AccountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, AuthConnectionID: conn.ID,
		Credentials: map[string]any{"client_id": conn.ClientID}, Extra: map[string]any{"openai_excel_bps": true, "openai_connection_kind": conn.Kind}}
	tracker := &auxiliaryRequestTestCache{deny: true}
	s := newCodexModelsAPIKeyTestService(&codexModelsHTTPUpstreamStub{})
	s.excelOAuthReauth = reauth
	s.concurrencyService = &ConcurrencyService{cache: tracker}
	_, err := s.FetchExcelBPSModelsList(t.Context(), account)
	require.Equal(t, http.StatusServiceUnavailable, infraerrors.Code(err), "%v", err)
	require.Equal(t, 1, tracker.claims)
	require.Zero(t, repo.writes)
	require.Zero(t, client.connectionCalls)
	require.Equal(t, "idle", conn.RefreshState)
	account.Extra[OpenAISIWCEnabledKey] = true
	require.False(t, account.IsExcelBPSEnabled())
	_, err = s.FetchExcelBPSModelsList(t.Context(), account)
	require.Error(t, err)
	require.Equal(t, 1, tracker.claims)
	require.Empty(t, client.proxies)
}
