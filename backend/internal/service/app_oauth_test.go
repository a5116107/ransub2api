package service

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestAppOAuthRegistration(t *testing.T) {
	db := new(sql.DB)
	for _, tc := range []struct {
		name       string
		cfg        *config.Config
		db         *sql.DB
		registered bool
	}{
		{"primary", &config.Config{}, db, true},
		{"gateway", &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}, db, false},
		{"simple", &config.Config{RunMode: config.RunModeSimple}, db, false},
		{"no database", &config.Config{}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys, err := ProvideAPIKeyServiceWithGroupProtection(nil, nil, nil, nil, nil, nil, tc.cfg, nil, nil, nil, nil, nil, nil, tc.db)
			require.NoError(t, err)
			require.Equal(t, tc.registered, keys.AppOAuth != nil)
		})
	}
}

func TestAppOAuthCumulativeQuota(t *testing.T) {
	p := postUsageBillingParams{Cost: &CostBreakdown{ActualCost: 0.25}, APIKey: &APIKey{Key: "personal"}, APIKeyService: &APIKeyService{}}
	require.False(t, p.shouldDeductAPIKeyQuota())
	p.APIKey.Key = "app:managed"
	require.True(t, p.shouldDeductAPIKeyQuota())
	p.Cost.ActualCost = 0
	require.False(t, p.shouldDeductAPIKeyQuota())
}

func TestAppOAuthConfiguration(t *testing.T) {
	a := OAuthApp{ClientID: "sample", Name: "Sample"}
	require.NoError(t, a.validate())
	require.Equal(t, "disabled", a.Status)
	require.Equal(t, "confirm", a.Consent)
	a.Status = "active"
	a.Allowed = []string{"profile"}
	a.Launch = "https://app.example/start"
	for _, bad := range []string{"https://*.example/callback", "https://app.example:99999/callback", "https://app.example;/callback", "http://app.example/callback", "https://app.example/callback#fragment", "https://app.example/callback?return_url=other", "https://user@app.example/"} {
		a.Redirects = []string{bad}
		require.Error(t, a.validate(), bad)
	}
	a.Redirects = []string{"https://app.example/callback"}
	require.NoError(t, a.validate())
	a.Display = "iframe"
	require.Error(t, a.validate())
	a.Parents = []string{"https://parent.example"}
	require.NoError(t, a.validate())
	a.Parents = []string{"https://PARENT.example:443/"}
	require.NoError(t, a.validate())
	require.Equal(t, []string{"https://parent.example"}, a.Parents)
	a.Required = []string{"email"}
	require.ErrorIs(t, a.validate(), invalidScope)
	a.Required = nil
	a.Allowed = append(a.Allowed, "inference:invoke")
	require.ErrorIs(t, a.validate(), groupUnavailable)
	a.GroupID = 1
	a.Model = "model"
	a.Models = []string{"other"}
	require.ErrorIs(t, a.validate(), modelUnavailable)
}

func TestAppOAuthIconValidation(t *testing.T) {
	webpFixture := "UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA"
	for _, icon := range []string{"", "builtin:chat:#2563eb", "https://cdn.example.com/icon.png?v=2", appIconPrefix + webpFixture} {
		require.True(t, validAppIcon(icon), icon)
	}
	for _, icon := range []string{"builtin:script:#000000", "builtin:chat:red", "http://cdn.example/icon.png", "https://user@cdn.example/icon.png", "javascript:alert(1)", appIconPrefix + "not-base64!", appIconPrefix + "UklGRgAAAABXRUJQ", appIconPrefix + strings.Repeat("A", 140000)} {
		require.False(t, validAppIcon(icon))
	}
}

func TestSameAppExceptIcon(t *testing.T) {
	old := OAuthApp{ClientID: "sample", Name: "Sample", Icon: "builtin:chat:#2563eb", Allowed: []string{"profile"}}
	new := old
	new.Icon = "https://cdn.example.com/icon.png"
	new.Parents = []string{}
	require.True(t, sameAppExceptIcon(old, new))
	new.Quota = 1
	require.False(t, sameAppExceptIcon(old, new))
	new = old
	new.Name = "Renamed"
	require.False(t, sameAppExceptIcon(old, new))
}

func TestAppOAuthEmptyPrincipal(t *testing.T) {
	var p *AppPrincipal
	require.False(t, p.Has("models:read"))
	require.False(t, p.Allows("test"))
	require.False(t, (&AppPrincipal{scopes: []string{"models:read"}}).Allows("test"))
}

func TestAppOAuthRetention(t *testing.T) {
	dsn := os.Getenv("APP_OAUTH_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`SET search_path TO pg_temp;
 CREATE TEMP TABLE oauth_app_codes AS SELECT i AS digest, now()-interval '1 minute' AS expires_at FROM generate_series(1,1001) i;
 INSERT INTO oauth_app_codes VALUES (1002,now()+interval '1 hour');
 CREATE TEMP TABLE oauth_app_sessions AS SELECT i AS id, now()-interval '1 minute' AS expires_at,now()-interval '1 minute' AS deadline FROM generate_series(1,1001) i;
 INSERT INTO oauth_app_sessions VALUES (1002,now()-interval '1 minute',now()+interval '1 day')`)
	require.NoError(t, err)
	require.NoError(t, cleanupExpiredAppOAuth(context.Background(), db))
	var digest, id int
	require.NoError(t, db.QueryRow(`SELECT (SELECT digest FROM oauth_app_codes),(SELECT id FROM oauth_app_sessions)`).Scan(&digest, &id))
	require.Equal(t, 1002, digest)
	require.Equal(t, 1002, id)
}

func TestAppOAuthRetentionScheduled(t *testing.T) {
	dsn := os.Getenv("APP_OAUTH_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(t *testing.T, q string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), q)
		require.NoError(t, err)
	}
	exec(t, `SET search_path TO pg_temp;
 CREATE TEMP TABLE oauth_app_codes(digest int PRIMARY KEY, expires_at timestamptz);
 CREATE TEMP TABLE oauth_app_sessions(id int PRIMARY KEY, deadline timestamptz)`)
	for _, tt := range []struct {
		name, policy     string
		enabled, invalid bool
	}{
		{"disabled with zero retention", `{"request_retention_days":0}`, false, false},
		{"enabled with invalid policy", `{broken`, true, true},
		{"disabled with invalid policy", `{"request_retention_days":-1}`, false, true},
		{"enabled with zero retention", `{"request_retention_days":0}`, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exec(t, `INSERT INTO oauth_app_codes SELECT i,now()-interval '1 minute' FROM generate_series(1,1000) i;
   INSERT INTO oauth_app_sessions SELECT i,now()-interval '1 minute' FROM generate_series(1,2000) i`)
			settings := newRuntimeSettingRepoStub()
			settings.values[SettingKeyOpsRuntimeLogConfig] = tt.policy
			repo := &dashboardAggregationRepoTestStub{}
			svc := &DashboardAggregationService{repo: repo, settingRepo: settings, db: db, lockCache: &fakeLeaderLockCache{}}
			svc.cfg.Enabled = tt.enabled
			if tt.enabled {
				svc.runScheduledAggregation()
			} else {
				svc.runScheduledRetention()
			}
			var n int
			require.NoError(t, db.QueryRow(`SELECT (SELECT count(*) FROM oauth_app_codes)+(SELECT count(*) FROM oauth_app_sessions)`).Scan(&n))
			require.Zero(t, n)
			require.Zero(t, repo.cleanupUsageCalls)
			require.Zero(t, repo.cleanupDedupCalls)
			require.Equal(t, tt.invalid, svc.lastRetentionCleanup.Load() == nil)
		})
	}
	exec(t, `ALTER TABLE oauth_app_sessions RENAME TO unavailable_sessions`)
	svc := &DashboardAggregationService{db: db, repo: &dashboardAggregationRepoTestStub{}, lockCache: &fakeLeaderLockCache{}}
	svc.runScheduledRetention()
	require.Nil(t, svc.lastRetentionCleanup.Load())
	exec(t, `ALTER TABLE unavailable_sessions RENAME TO oauth_app_sessions`)
	svc.runScheduledRetention()
	require.NotNil(t, svc.lastRetentionCleanup.Load())
}
