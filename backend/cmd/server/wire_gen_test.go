package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/mihomo"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestProvideServiceBuildInfo(t *testing.T) {
	in := handler.BuildInfo{
		Version:   "v-test",
		BuildType: "release",
	}
	out := provideServiceBuildInfo(in)
	require.Equal(t, in.Version, out.Version)
	require.Equal(t, in.BuildType, out.BuildType)
}

func minimalCleanup(concurrency *service.ConcurrencyService, rdb *redis.Client, gemini *service.GeminiCachedContentService) func() {
	cfg := &config.Config{}

	oauthSvc := service.NewOAuthService(nil, nil)
	openAIOAuthSvc := service.NewOpenAIOAuthService(nil, nil)
	geminiOAuthSvc := service.NewGeminiOAuthService(nil, nil, nil, nil, cfg)
	antigravityOAuthSvc := service.NewAntigravityOAuthService(nil)

	tokenRefreshSvc := service.NewTokenRefreshService(
		nil,
		oauthSvc,
		openAIOAuthSvc,
		geminiOAuthSvc,
		antigravityOAuthSvc,
		nil,
		nil,
		cfg,
		nil,
	)
	accountExpirySvc := service.NewAccountExpiryService(nil, time.Second)
	codexVersionSyncSvc := service.NewOpenAICodexVersionSyncService(nil, nil, nil, time.Second)
	claudeCodeVersionSyncSvc := service.NewClaudeCodeVersionSyncService(nil, nil, nil, time.Second)
	proxyExpirySvc := service.NewProxyExpiryService(nil, time.Second)
	subscriptionExpirySvc := service.NewSubscriptionExpiryService(nil, time.Second)
	pricingSvc := service.NewPricingService(cfg, nil)
	emailQueueSvc := service.NewEmailQueueService(nil, 1)
	billingCacheSvc := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	idempotencyCleanupSvc := service.NewIdempotencyCleanupService(nil, cfg)
	schedulerSnapshotSvc := service.NewSchedulerSnapshotService(nil, nil, nil, nil, cfg)
	opsSystemLogSinkSvc := service.NewOpsSystemLogSink(nil)
	accountPerformanceSvc := service.NewAccountPerformanceService(nil)

	return provideCleanup(
		service.NewBalanceNotifyService(nil, nil, nil),
		nil, // provider refresh worker
		nil, // QQ community worker
		nil, // auto credit email worker
		nil, // default/full runtime configuration
		nil, // request capture manager
		nil, // entClient
		rdb,
		&service.OpsMetricsCollector{},
		&service.OpsAggregationService{},
		&service.OpsAlertEvaluatorService{},
		&service.OpsCleanupService{},
		&service.OpsScheduledReportService{},
		opsSystemLogSinkSvc,
		nil, // opsService
		nil, // opsIngressRejectAggregator
		nil, // apiKeyService
		concurrency,
		nil, // authCacheInvalidationWorker
		schedulerSnapshotSvc,
		tokenRefreshSvc,
		accountExpirySvc,
		nil, // cnProviderBalanceCheck
		codexVersionSyncSvc,
		claudeCodeVersionSyncSvc,
		proxyExpirySvc,
		subscriptionExpirySvc,
		&service.UsageCleanupService{},
		idempotencyCleanupSvc,
		gemini,
		&service.BatchImageCleanupService{},
		nil, // batchImageWorker
		pricingSvc,
		emailQueueSvc,
		billingCacheSvc,
		&service.UsageRecordWorkerPool{},
		nil, // usageBillingLanes
		&service.SubscriptionService{},
		oauthSvc,
		openAIOAuthSvc,
		geminiOAuthSvc,
		antigravityOAuthSvc,
		nil, // grokOAuth
		nil, // openAIGateway
		nil, // scheduledTestRunner
		nil, // controlledExperiment
		nil, // accountOps
		accountPerformanceSvc,
		nil, // openAIRelogin
		nil, // accountTokenGuard
		nil, // accountTokenGuardV2
		nil, // backupSvc
		nil, // paymentOrderExpiry
		nil, // channelMonitorRunner
		nil, // channelMonitorV2Aggregator
		nil, // channelMonitorV3Prober
		nil, // quotaFlusher
		nil, // upstreamBillingProbe
		nil, // ollamaCloudUsage
		nil, // opencodeGoUsage
		nil, // auditLog
		nil, // openAIAutoReset
		nil, // promptAudit
		nil, // pluginManager
		nil, // cyberModeration
	)
}

func TestProvideCleanup_WithMinimalDependencies_NoPanic(t *testing.T) {
	require.NotPanics(t, minimalCleanup(nil, nil, service.NewGeminiCachedContentService(nil, nil, nil)))
}

type cleanupRuntime struct {
	service.ConcurrencyCache
	stopping chan struct{}
	release  chan struct{}
}

func (c *cleanupRuntime) RunRegionalRuntime(ctx context.Context) {
	<-ctx.Done()
	close(c.stopping)
	<-c.release
}

type cleanupGeminiRepo struct {
	service.GeminiCachedContentRepository
	scanning chan struct{}
	release  chan struct{}
}

func (r *cleanupGeminiRepo) ListStaleMutations(context.Context, int) ([]int64, error) {
	close(r.scanning)
	<-r.release
	return nil, nil
}

func cleanupRedisClient() (*redis.Client, error) {
	dial := errors.New("cleanup test dial")
	rdb := redis.NewClient(&redis.Options{
		Addr:       "127.0.0.1:6379", // no platform DNS inside synctest
		MaxRetries: -1,
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			return nil, dial
		},
	})
	return rdb, dial
}

func TestProvideCleanupJoinsGeminiBeforeRegionalRuntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &cleanupGeminiRepo{scanning: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(repo.release) })
		defer release()
		runtime := &cleanupRuntime{stopping: make(chan struct{}), release: make(chan struct{})}
		close(runtime.release)
		cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
		svc := service.ProvideConcurrencyService(runtime, nil, cfg, nil)
		defer svc.StopAPIKeyQueue()
		gemini := service.ProvideGeminiCachedContentService(repo, nil, &config.Config{})
		<-repo.scanning
		manager := mihomo.New(t.TempDir())
		defer mihomo.CloseAll()
		rdb, dial := cleanupRedisClient()
		cleanup := minimalCleanup(svc, rdb, gemini)
		// A previous timeout must not let a retry skip the still-live worker.
		for range 2 {
			done := make(chan struct{})
			go func() { cleanup(); close(done) }()
			synctest.Wait()
			select {
			case <-runtime.stopping:
				t.Fatal("regional runtime stopped under cache recovery")
			case <-done:
				t.Fatal("cleanup returned before the join deadline")
			default:
			}
			time.Sleep(11 * time.Second)
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Fatal("cleanup missed its total deadline")
			}
			select {
			case <-runtime.stopping:
				t.Fatal("timeout stopped the runtime under cache recovery")
			default:
			}
			require.ErrorIs(t, rdb.Ping(t.Context()).Err(), dial)
			require.NoError(t, manager.SetSubscriptionDownloadMode(t.Context(), mihomo.SubscriptionDownloadDirect))
		}
		release()
		cleanup()
		select {
		case <-runtime.stopping:
		default:
			t.Fatal("retry did not stop the regional runtime")
		}
		require.ErrorIs(t, rdb.Ping(t.Context()).Err(), redis.ErrClosed)
		require.ErrorContains(t, manager.SetSubscriptionDownloadMode(t.Context(), mihomo.SubscriptionDownloadAuto), "service is stopping")
	})
}

func TestProvideCleanupJoinsRegionalRuntimeBeforeDependencies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := &cleanupRuntime{stopping: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(runtime.release) })
		defer release()
		cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
		svc := service.ProvideConcurrencyService(runtime, nil, cfg, nil)
		rdb, dial := cleanupRedisClient()
		manager := mihomo.New(t.TempDir())
		defer mihomo.CloseAll()
		cleanup := minimalCleanup(svc, rdb, nil)
		done := make(chan struct{})
		go func() { cleanup(); close(done) }()
		<-runtime.stopping
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("cleanup returned before the join deadline")
		default:
		}
		require.ErrorIs(t, rdb.Ping(t.Context()).Err(), dial)
		// Let the real application timeout expire on the fake clock. No
		// dependent worker or client should have been stopped on this path.
		time.Sleep(11 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("cleanup failed to respect its total budget")
		}
		require.ErrorIs(t, rdb.Ping(t.Context()).Err(), dial)
		require.NoError(t, manager.SetSubscriptionDownloadMode(t.Context(), mihomo.SubscriptionDownloadDirect))
		release()
		cleanup()
		require.ErrorContains(t, manager.SetSubscriptionDownloadMode(t.Context(), mihomo.SubscriptionDownloadAuto), "service is stopping")
		require.ErrorIs(t, rdb.Ping(t.Context()).Err(), redis.ErrClosed)
	})
}
