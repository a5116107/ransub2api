//go:build integration

package repository

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/assertions"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Connection details travel only over the child stdin, never arguments, logs,
// or committed configuration. Each process owns its DB pool and HTTP client.
type monitoringBudgetNodeCommand struct {
	Mode          string
	DSN           string
	RedisAddress  string
	RedisDB       int
	Site          string
	Certificate   []byte
	Path          string
	Method        string
	Header        http.Header
	Requests      int
	TimeoutMillis int
	Recovery      bool
	Tick          time.Time
	ObserveQueue  bool
	Order         service.MonitoringProbeBudgetOrder
}

type monitoringBudgetNodeReply struct {
	Status int    `json:"status"`
	Reason string `json:"reason,omitempty"`
	Scope  string `json:"scope,omitempty"`
	State  string `json:"state,omitempty"`
}

const monitoringBudgetNodeFrame = "monitoring-node-result:"

func writeMonitoringBudgetNodeReply(w io.Writer, reply monitoringBudgetNodeReply) error {
	raw, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s%s\n", monitoringBudgetNodeFrame, raw)
	return err
}

func TestMonitoringProbeBudgetProcessNode(t *testing.T) {
	if os.Getenv("SUB2API_MONITORING_BUDGET_PROCESS") != "1" {
		return
	}
	var command monitoringBudgetNodeCommand
	require.NoError(t, json.NewDecoder(io.LimitReader(os.Stdin, 64<<10)).Decode(&command))
	require.True(t, command.Requests > 0 && command.Requests <= 100)
	db, err := sql.Open("postgres", command.DSN)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(8)
	budget := service.NewMonitoringProbeBudgetService(NewMonitoringProbeBudgetRepository(db))
	if command.Mode == "billing" {
		runMonitoringBillingNode(t, command, db, budget)
		return
	}
	if command.Mode == "v3" || command.Mode == "group" || command.Mode == "scheduled" || command.Mode == "v2" {
		runMonitoringGroupProbeNode(t, command, db, budget)
		return
	}
	if command.Mode == "ollama" || command.Mode == "ollama_lease" {
		runMonitoringOllamaNode(t, command, db)
		return
	}
	if command.Mode == "opencode" || command.Mode == "opencode_lease" {
		runMonitoringOpenCodeNode(t, command, db)
		return
	}
	if command.Mode == "cn" {
		runMonitoringCNNode(t, command, db, budget)
		return
	}
	if command.Mode == "v1" {
		runMonitoringV1Node(t, command, db)
		return
	}
	require.Empty(t, command.Mode)
	client := &http.Client{Timeout: 15 * time.Second}
	defer client.CloseIdleConnections()
	var outputMu sync.Mutex
	var outputErr error
	var wg sync.WaitGroup
	for range command.Requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := t.Context()
			if command.TimeoutMillis > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(command.TimeoutMillis)*time.Millisecond)
				defer cancel()
			}
			ctx = budget.Context(ctx, command.Site, command.Recovery)
			ctx = service.WithMonitoringProbeOrder(ctx, command.Order.DueAt, command.Order.ReviewAt)
			reply := monitoringBudgetNodeReply{}
			req, requestErr := http.NewRequestWithContext(ctx, command.Method, command.Site+command.Path, nil)
			if requestErr == nil {
				req.Header = command.Header.Clone()
				var response *http.Response
				response, requestErr = service.MonitoringProbeHTTPClient(ctx, client).Do(req)
				if response != nil {
					reply.Status = response.StatusCode
					_, readErr := io.Copy(io.Discard, response.Body)
					requestErr = errors.Join(requestErr, readErr, response.Body.Close())
				}
			}
			if requestErr != nil {
				var denial *service.MonitoringProbeBudgetDenial
				switch {
				case errors.As(requestErr, &denial):
					reply.Reason, reply.Scope = denial.Reason, denial.Scope
				case service.IsMonitoringProbeBudgetFailure(requestErr):
					reply.Reason = "budget_unavailable"
				default:
					reply.Reason = "transport_error"
				}
			}
			outputMu.Lock()
			if err := writeMonitoringBudgetNodeReply(os.Stdout, reply); err != nil && outputErr == nil {
				outputErr = err
			}
			outputMu.Unlock()
		}()
	}
	wg.Wait()
	require.NoError(t, outputErr)
}

func runMonitoringBillingNode(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB, budget *service.MonitoringProbeBudgetService) {
	t.Helper()
	require.Equal(t, 1, command.Requests)
	require.NotEmpty(t, command.RedisAddress)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	rdb := redisclient.NewClient(&redisclient.Options{Addr: command.RedisAddress, DB: command.RedisDB})
	defer func() { _ = rdb.Close() }()
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	upstream := assertions.Type[*httpUpstreamService](t, NewHTTPUpstream(cfg))
	defer func() {
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		for _, entry := range upstream.clients {
			entry.client.CloseIdleConnections()
		}
	}()
	accounts := newAccountRepositoryWithSQL(client, db, nil)
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	runner := service.NewUpstreamBillingProbeService(accounts, tester, service.NewSettingService(NewSettingRepository(client), cfg))
	runner.SetMonitoringBudget(budget)
	runner.SetLeaderLock(NewLeaderLockCache(rdb), db)
	defer runner.Stop()
	require.NoError(t, runner.RunDue(t.Context()))
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: http.StatusOK}))
}

func runMonitoringCNNode(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB, budget *service.MonitoringProbeBudgetService) {
	t.Helper()
	require.Equal(t, 1, command.Requests)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	rdb := redisclient.NewClient(&redisclient.Options{Addr: command.RedisAddress, DB: command.RedisDB})
	defer func() { _ = rdb.Close() }()
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	cfg.Gateway.CNProviders.BalanceCheckEnabled = true
	upstream := NewHTTPUpstream(cfg)
	native := pr612NativeTransport(t, upstream)
	defer func() {
		native.mu.Lock()
		defer native.mu.Unlock()
		for _, entry := range native.clients {
			entry.client.CloseIdleConnections()
		}
	}()
	accounts := NewAccountRepository(client, db, nil)
	interval, lifetime := time.Second, 3200*time.Millisecond
	if command.TimeoutMillis > 0 {
		require.LessOrEqual(t, command.TimeoutMillis, 10000)
		interval, lifetime = 4*time.Second, time.Duration(command.TimeoutMillis)*time.Millisecond
	}
	runner := service.NewCNProviderBalanceCheckService(accounts, service.NewCNProviderBalanceService(accounts, nil, upstream, cfg), nil, cfg, interval)
	runner.SetMonitoringBudget(budget)
	runner.SetLeaderLock(NewLeaderLockCache(rdb))
	defer runner.Stop()
	runner.Start()
	if command.TimeoutMillis > 0 {
		require.Eventually(t, func() bool {
			var completed int
			err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM accounts WHERE extra->>'deepseek_balance_updated_at' IS NOT NULL`).Scan(&completed)
			return err == nil && completed == 1
		}, lifetime, 10*time.Millisecond, "the first original CN timer must persist its completed balance observation")
	} else {
		select {
		case <-time.After(lifetime):
		case <-t.Context().Done():
			t.Fatal("CN process context expired")
		}
	}
	runner.Stop()
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: http.StatusOK}))
}

func runMonitoringV1Node(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB) {
	t.Helper()
	require.True(t, command.TimeoutMillis > 0 && command.TimeoutMillis <= 90000)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	cfg := &config.Config{}
	settings := service.NewSettingService(NewSettingRepository(client), cfg)
	cert, err := x509.ParseCertificate(command.Certificate)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(command.Site, "https://"))
		}}
	defer transport.CloseIdleConnections()
	// V1 meters generation and HEAD itself; its pinned fixture must not pass
	// through HTTPUpstream's second instrumentation or invent HEAD credentials.
	t.Cleanup(service.SetChannelMonitorHTTPClientForTesting(&http.Client{Transport: transport, Timeout: 15 * time.Second}))
	monitors := service.ProvideChannelMonitorService(NewChannelMonitorRepository(client, db), ollamaBudgetFixtureEncryptor{}, settings, cfg, nil, NewMonitoringProbeBudgetRepository(db))
	runner := service.NewChannelMonitorRunner(monitors, settings)
	monitors.SetScheduler(runner)
	defer runner.Stop()
	runner.Start()
	select {
	case <-time.After(time.Duration(command.TimeoutMillis) * time.Millisecond):
	case <-t.Context().Done():
	}
	runner.Stop()
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: http.StatusOK}))
}

func runMonitoringOpenCodeNode(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB) {
	t.Helper()
	require.Equal(t, 1, command.Requests)
	endpoint, err := url.Parse(command.Site)
	require.NoError(t, err)
	require.Equal(t, "https", endpoint.Scheme)
	require.NotEmpty(t, endpoint.Host)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	rdb := redisclient.NewClient(&redisclient.Options{Addr: command.RedisAddress, DB: command.RedisDB})
	defer func() { _ = rdb.Close() }()
	cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
	accounts := service.AccountRepository(newAccountRepositoryWithSQL(client, db, nil))
	if command.Mode == "opencode_lease" {
		accounts = &monitoringOpenCodeLeaseAccounts{accountRepository: newAccountRepositoryWithSQL(client, db, nil)}
	}
	runner := service.ProvideOpenCodeGoUsageService(accounts, monitoringBudgetPinnedUpstream(t, endpoint.Host, command.Certificate),
		service.NewSettingService(NewSettingRepository(client), cfg), NewLeaderLockCache(rdb), db, cfg, NewMonitoringProbeBudgetRepository(db))
	defer runner.Stop()
	runErr := runner.RunDue(t.Context())
	status := http.StatusOK
	if command.Mode == "opencode_lease" {
		require.ErrorContains(t, runErr, "leader lock lost")
		status = http.StatusServiceUnavailable
	} else {
		require.NoError(t, runErr)
	}
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: status}))
}

type monitoringOpenCodeLeaseAccounts struct{ *accountRepository }

func (r *monitoringOpenCodeLeaseAccounts) ListOpenCodeGoUsageGroupAccounts(ctx context.Context, anchors []*service.Account) ([]service.Account, error) {
	select {
	case <-time.After(19 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.accountRepository.ListOpenCodeGoUsageGroupAccounts(ctx, anchors)
}

func runMonitoringOllamaNode(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB) {
	t.Helper()
	require.Equal(t, 1, command.Requests)
	require.NotEmpty(t, command.RedisAddress)
	endpoint, err := url.Parse(command.Site)
	require.NoError(t, err)
	require.Equal(t, "https", endpoint.Scheme)
	require.NotEmpty(t, endpoint.Host)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	rdb := redisclient.NewClient(&redisclient.Options{Addr: command.RedisAddress, DB: command.RedisDB})
	defer func() { _ = rdb.Close() }()
	cfg := &config.Config{Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
	cfg.Totp.EncryptionKeyConfigured = true
	upstream := monitoringBudgetPinnedUpstream(t, endpoint.Host, command.Certificate)
	accounts := service.AccountRepository(newAccountRepositoryWithSQL(client, db, nil))
	if command.Mode == "ollama_lease" {
		accounts = &monitoringOllamaLeaseAccounts{accountRepository: newAccountRepositoryWithSQL(client, db, nil)}
	}
	runner := service.ProvideOllamaCloudUsageService(accounts, upstream,
		service.NewSettingService(NewSettingRepository(client), cfg), ollamaBudgetFixtureEncryptor{}, cfg,
		NewLeaderLockCache(rdb), db, NewMonitoringProbeBudgetRepository(db))
	defer runner.Stop()
	runErr := runner.RunDue(t.Context())
	scan := runner.MonitoringRuntime().LastScan
	require.NotNil(t, scan)
	status := http.StatusOK
	if command.Mode == "ollama_lease" {
		require.Error(t, runErr)
		require.Equal(t, "coordination_unavailable", scan.State)
		require.Nil(t, scan.Candidates)
		status = http.StatusServiceUnavailable
	} else {
		require.NoError(t, runErr)
	}
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: status, Reason: scan.State}))
}

// Storage latency keeps the native four-request wave in flight at the real
// first renewal. All actual reads/writes still use the original SQL repository.
type monitoringOllamaLeaseAccounts struct{ *accountRepository }

func (r *monitoringOllamaLeaseAccounts) ListOllamaCloudUsageGroupAccounts(ctx context.Context, anchors []*service.Account) ([]service.Account, error) {
	select {
	case <-time.After(19 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.accountRepository.ListOllamaCloudUsageGroupAccounts(ctx, anchors)
}

type monitoringScheduledNodePlans struct {
	service.ScheduledTestPlanRepository
	service.QualitySharedBatchRepository
	finalizations int
	scanAt        atomic.Int64
	done          chan struct{}
	once          sync.Once
}

func (r *monitoringScheduledNodePlans) FinalizeQualityBatches(ctx context.Context) error {
	if err := r.QualitySharedBatchRepository.FinalizeQualityBatches(ctx); err != nil {
		return err
	}
	r.finalizations++
	if r.finalizations == 2 {
		r.once.Do(func() { close(r.done) })
	}
	return nil
}

func (r *monitoringScheduledNodePlans) ListDue(ctx context.Context, now time.Time) ([]*service.ScheduledTestPlan, error) {
	r.scanAt.Store(now.UnixMicro())
	plans, err := r.ScheduledTestPlanRepository.ListDue(ctx, now)
	if err == nil && len(plans) == 0 {
		r.once.Do(func() { close(r.done) })
	}
	return plans, err
}

func runMonitoringGroupProbeNode(t *testing.T, command monitoringBudgetNodeCommand, db *sql.DB, budget *service.MonitoringProbeBudgetService) {
	t.Helper()
	require.Equal(t, 1, command.Requests)
	require.NotEmpty(t, command.RedisAddress)
	require.False(t, command.Tick.IsZero())
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	rdb := redisclient.NewClient(&redisclient.Options{Addr: command.RedisAddress, DB: command.RedisDB})
	defer func() { _ = rdb.Close() }()
	cfg := &config.Config{Timezone: "UTC", Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true, AllowPrivateHosts: true}}}
	cfg.Default.RateMultiplier = 1
	settingRepo := NewSettingRepository(client)
	settings := service.NewSettingService(settingRepo, cfg)
	upstream := NewHTTPUpstream(cfg)
	native := pr612NativeTransport(t, upstream)
	defer func() {
		native.mu.Lock()
		defer native.mu.Unlock()
		for _, entry := range native.clients {
			entry.client.CloseIdleConnections()
		}
	}()
	accounts := NewAccountRepository(client, db, nil)
	concurrency := service.NewConcurrencyService(NewConcurrencyCache(rdb, 1, 60))
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, nil, NewGatewayCache(rdb), cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, nil, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	defer gateway.StopOpenAICodexTicketHarvester()
	defer gateway.CloseOpenAIWSPool()
	tester := service.NewAccountTestService(accounts, nil, nil, nil, nil, upstream, cfg, nil)
	tester.SetMonitoringBudget(budget)
	groups := service.NewPelicanGroupTestService(NewPelicanGroupTestRepository(db), NewGroupRepository(client, db), nil, gateway, concurrency, tester, nil, nil)
	var queueState string
	switch command.Mode {
	case "group":
		groups.RunDue(t.Context(), command.Tick)
	case "scheduled", "v2":
		original := NewScheduledTestPlanRepository(db)
		batches, ok := original.(service.QualitySharedBatchRepository)
		require.True(t, ok)
		plans := &monitoringScheduledNodePlans{ScheduledTestPlanRepository: original, QualitySharedBatchRepository: batches, done: make(chan struct{})}
		monitor := service.ProvideChannelMonitorV2Service(NewChannelMonitorV2Repository(db), settings, groups)
		budget.SetGroupProbeQueues(monitor, nil)
		runtime := &config.Config{Timezone: cfg.Timezone, Runtime: config.RuntimeConfig{Role: config.RuntimeRoleGateway}}
		scheduled := service.ProvideScheduledTestService(original, NewScheduledTestResultRepository(db), NewQualityRuleTemplateRepository(client, db), tester)
		moderation := service.NewContentModerationService(settingRepo, nil, nil, nil, nil, nil, nil, nil)
		judge := service.NewQualityJudgeService(accounts, NewGroupRepository(client, db), concurrency, tester, moderation, NewMonitoringProbeBudgetRepository(db))
		runner := service.ProvideScheduledTestRunnerService(plans,
			scheduled, tester, nil, runtime, judge, nil, groups, monitor, concurrency, nil)
		defer runner.Stop()
		runner.Start()
		select {
		case <-plans.done:
		case <-time.After(80 * time.Second):
			t.Fatal("original scheduled cron did not finish its first real batch")
		}
		// The native account finalizer precedes the runner's deferred parallel
		// group join. Observe that same scan's persisted inventory before Stop;
		// an early test shutdown must not cancel otherwise healthy group work.
		scanAt := plans.scanAt.Load()
		require.Positive(t, scanAt)
		require.Eventually(t, func() bool {
			var pending int
			err := db.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM scheduled_test_plans WHERE running_until IS NOT NULL)+
 (SELECT count(*) FROM pelican_group_test_plans WHERE running_until IS NOT NULL OR enabled AND next_run_at<=$1)`, time.UnixMicro(scanAt)).Scan(&pending)
			return err == nil && pending == 0
		}, 20*time.Second, 20*time.Millisecond, "both original native lanes must settle before the test parent stops their cron")
		if command.Mode == "v2" {
			// An empty account inventory finishes before the parallel candy batch.
			// Read the existing runtime projection; do not stop its parent early.
			require.Eventually(t, func() bool {
				summary, err := budget.Summary(t.Context())
				return err == nil && summary != nil && summary.Coverage != nil && summary.Coverage.GroupProbeQueues != nil &&
					summary.Coverage.GroupProbeQueues.V2 != nil && (summary.Coverage.GroupProbeQueues.V2.State == "coordination_unavailable" ||
					summary.Coverage.GroupProbeQueues.V2.Cycle != nil && summary.Coverage.GroupProbeQueues.V2.Cycle.FinishedAt != nil)
			}, 20*time.Second, 20*time.Millisecond, "original candy batch must settle before its cron parent stops")
			if command.ObserveQueue {
				summary, err := budget.Summary(t.Context())
				require.NoError(t, err)
				queueState = summary.Coverage.GroupProbeQueues.V2.State
			}
		}
		runner.Stop()
	default:
		prober := service.NewChannelMonitorV3Prober(NewChannelMonitorV3Repository(db), groups, settings)
		defer prober.Stop()
		prober.RunDue(t.Context(), command.Tick)
		if command.ObserveQueue {
			queueState = prober.MonitoringRuntime().State
		}
	}
	require.NoError(t, writeMonitoringBudgetNodeReply(os.Stdout, monitoringBudgetNodeReply{Status: http.StatusOK, State: queueState}))
}

type monitoringBudgetNode struct {
	pid  int
	wait func()
}

func startMonitoringBudgetNode(t *testing.T, command monitoringBudgetNodeCommand, replies chan<- monitoringBudgetNodeReply) monitoringBudgetNode {
	t.Helper()
	input, err := json.Marshal(command)
	require.NoError(t, err)
	executable, err := os.Executable()
	require.NoError(t, err)
	lifetime := 30 * time.Second
	if command.Mode == "ollama_lease" || command.Mode == "opencode_lease" {
		lifetime = 70 * time.Second // Original two-minute lease renews at forty seconds.
	}
	if command.Mode == "scheduled" || command.Mode == "v2" {
		lifetime = 95 * time.Second // A real minute boundary plus the original ten-second delay.
	}
	if command.Mode == "v1" {
		lifetime = time.Duration(command.TimeoutMillis)*time.Millisecond + 20*time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), lifetime)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestMonitoringProbeBudgetProcessNode$")
	cmd.Env = append(os.Environ(), "SUB2API_MONITORING_BUDGET_PROCESS=1")
	cmd.Stdin = bytes.NewReader(input)
	// Do not surface connection or upstream details from a failing child.
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	done := make(chan struct{})
	var runErr, decodeErr error
	var diagnostics []string
	go func() {
		defer close(done)
		reader := bufio.NewScanner(stdout)
		// Keep only source locations and known failure labels, never raw child
		// logs, connection strings, credentials or upstream response bodies.
		location := regexp.MustCompile(`[a-zA-Z0-9_]+_test\.go:\d+`)
		reader.Buffer(make([]byte, 4096), 1<<20)
		received := 0
		for reader.Scan() {
			line := reader.Text()
			if !strings.HasPrefix(line, monitoringBudgetNodeFrame) {
				if found := location.FindString(line); found != "" && len(diagnostics) < 12 {
					diagnostics = append(diagnostics, found)
				}
				if strings.Contains(line, "WARNING: DATA RACE") {
					diagnostics = append(diagnostics, "race_detector")
				}
				continue // Framework logs are not control messages or diagnostics.
			}
			var reply monitoringBudgetNodeReply
			if decodeErr = json.Unmarshal([]byte(strings.TrimPrefix(line, monitoringBudgetNodeFrame)), &reply); decodeErr != nil {
				break
			}
			received++
			replies <- reply
		}
		if decodeErr == nil {
			decodeErr = reader.Err()
		}
		if received != command.Requests && decodeErr == nil {
			decodeErr = io.ErrUnexpectedEOF
		}
		_, _ = io.Copy(io.Discard, stdout)
		runErr = cmd.Wait()
		if decodeErr != nil && received < command.Requests {
			replies <- monitoringBudgetNodeReply{Reason: "node_output_incomplete"}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return monitoringBudgetNode{pid: cmd.Process.Pid, wait: func() {
		t.Helper()
		<-done
		require.NoError(t, runErr, "isolated monitoring node exited unsuccessfully; sanitized locations: %v", diagnostics)
		require.NoError(t, decodeErr, "isolated monitoring node returned incomplete results")
	}}
}

func monitoringBudgetNodeDSN(t *testing.T, db *sql.DB) string {
	t.Helper()
	u, err := url.Parse(integrationPostgresDSN)
	require.NoError(t, err)
	var name string
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT current_database()`).Scan(&name))
	u.Path = "/" + name
	return u.String()
}

func receiveMonitoringBudgetReply(t *testing.T, replies <-chan monitoringBudgetNodeReply) monitoringBudgetNodeReply {
	t.Helper()
	select {
	case reply := <-replies:
		return reply
	case <-time.After(20 * time.Second):
		t.Fatal("isolated monitoring node did not return its bounded request result")
		return monitoringBudgetNodeReply{}
	}
}

func waitMonitoringBudgetTime(t *testing.T, at time.Time) {
	t.Helper()
	timer := time.NewTimer(max(0, time.Until(at)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		require.NoError(t, t.Context().Err())
	}
}

func TestMonitoringManagementNativeAutomaticWaitAndRecovery(t *testing.T) {
	for _, channel := range []string{"billing", "cn", "opencode", "ollama"} {
		t.Run(channel, func(t *testing.T) {
			db, client := newBillingAuditDatabase(t)
			ctx := t.Context()
			options := *integrationRedis.Options()
			options.DB = 8
			rdb := redisclient.NewClient(&options)
			t.Cleanup(func() { _ = rdb.Close() })
			size, err := rdb.DBSize(ctx).Result()
			require.NoError(t, err)
			require.Zero(t, size, "native management fixture needs an unused isolated Redis DB")
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				require.NoError(t, rdb.FlushDB(cleanup).Err())
				size, err := rdb.DBSize(cleanup).Result()
				require.NoError(t, err)
				require.Zero(t, size)
			})
			var calls, invalid atomic.Int64
			const key = "native-management-wait-fixture"
			body, err := os.ReadFile("../service/testdata/ollama_settings_usage.html")
			require.NoError(t, err)
			handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet {
					invalid.Add(1)
					http.Error(w, "unexpected native management method", http.StatusBadRequest)
					return
				}
				if channel == "ollama" {
					if req.URL.Path != "/settings" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "wos-session="+key {
						invalid.Add(1)
						http.Error(w, "unexpected settings identity", http.StatusBadRequest)
						return
					}
					calls.Add(1)
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write(body)
					return
				}
				if req.Header.Get("Authorization") != "Bearer "+key {
					invalid.Add(1)
					http.Error(w, "unexpected management identity", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch req.URL.Path {
				case "/v1/sub2api/billing":
					calls.Add(1)
					_, _ = fmt.Fprintf(w, `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":0.03,"resolved_rate_multiplier":0.03,"peak_rate_enabled":false,"effective_rate_multiplier":0.03,"observed_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
				case "/v1/usage":
					calls.Add(1)
					_, _ = io.WriteString(w, `{"mode":"unrestricted","isValid":true,"remaining":12.34,"unit":"USD","balance":12.34}`)
				case "/tenant/user/balance":
					calls.Add(1)
					_, _ = io.WriteString(w, `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10"}]}`)
				case "/zen/go/v1/usage":
					calls.Add(1)
					_, _ = io.WriteString(w, `{"usage":{"rolling":{"status":"ok","percent":6},"weekly":{"status":"ok","percent":2},"monthly":{"status":"ok","percent":1}}}`)
				default:
					invalid.Add(1)
					http.NotFound(w, req)
				}
			})
			var server *httptest.Server
			if channel == "opencode" || channel == "ollama" {
				server = httptest.NewTLSServer(handler)
			} else {
				server = httptest.NewServer(handler)
			}
			t.Cleanup(server.Close)
			settings := NewSettingRepository(client)
			a := &service.Account{Name: "native-wait-" + channel, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 2,
				Credentials: map[string]any{"api_key": key, "base_url": server.URL}, Extra: map[string]any{"manual_note": "preserved"}}
			site, snapshotKey, want := server.URL, "upstream_billing_probe", int64(2)
			command := monitoringBudgetNodeCommand{Mode: channel, DSN: monitoringBudgetNodeDSN(t, db), RedisAddress: options.Addr,
				RedisDB: options.DB, Requests: 1, Site: server.URL}
			switch channel {
			case "billing":
				a.Extra["upstream_billing_probe_enabled"] = true
				a.Extra["upstream_billing_rate_sync_enabled"] = false
				require.NoError(t, settings.Set(ctx, service.SettingKeyUpstreamBillingProbeSettings, `{"enabled":true,"interval_minutes":5}`))
			case "cn":
				a.Platform = service.PlatformDeepseek
				a.Credentials["base_url"], a.Credentials["account_mode"] = server.URL+"/tenant", service.AccountModePayG
				// CN's fixed-provider adapter derives its physical site from the
				// final origin, not the configurable balance endpoint's path.
				site, snapshotKey, want = server.URL, "", 1
				command.TimeoutMillis = 10000 // Observe and drain one original four-second timer, not repeated fixture scans.
			case "opencode":
				a.Credentials["base_url"] = "https://opencode.ai/zen/go/v1"
				a.Extra[service.OpenCodeGoUsageAutoRefreshExtraKey] = true
				site, snapshotKey, want = "https://opencode.ai", service.OpenCodeGoUsageSnapshotExtraKey, 1
				command.Certificate = server.Certificate().Raw
				require.NoError(t, settings.Set(ctx, service.SettingKeyOpenCodeGoUsageSettings, `{"enabled":true,"interval_minutes":60,"debounce_minutes":1}`))
			case "ollama":
				a.Credentials["base_url"] = "https://ollama.com"
				a.Extra[service.OllamaCloudUsageSessionExtraKey] = "wos-session=" + key
				a.Extra[service.OllamaCloudUsageAutoRefreshExtraKey] = true
				site, snapshotKey, want = "https://ollama.com", service.OllamaCloudUsageSnapshotExtraKey, 1
				command.Certificate = server.Certificate().Raw
				require.NoError(t, settings.Set(ctx, service.SettingKeyOllamaCloudUsageSettings, `{"enabled":true,"interval_minutes":60,"debounce_minutes":1}`))
			}
			accounts := NewAccountRepository(client, db, nil)
			require.NoError(t, accounts.Create(ctx, a))
			var before string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra::text FROM accounts WHERE id=$1`, a.ID).Scan(&before))
			budget := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			policy.SiteConcurrency = 1
			_, err = budget.SaveSettings(ctx, policy)
			require.NoError(t, err)
			canonical, err := service.CanonicalNewAPISite(site)
			require.NoError(t, err)
			held, err := budget.Acquire(ctx, service.MonitoringProbeBudgetRequest{SiteHash: fmt.Sprintf("%x", sha256.Sum256([]byte(canonical))), KeyHashes: []string{"fixture-only-held-key"}})
			require.NoError(t, err)
			replies := make(chan monitoringBudgetNodeReply, 1)
			node := startMonitoringBudgetNode(t, command, replies)
			require.Eventually(t, func() bool { return monitoringFairWaiters(t, db) == 1 }, 7*time.Second, 5*time.Millisecond, "the original native management entry must reach its shared site slot")
			waitMonitoringBudgetTime(t, time.Now().Add(1250*time.Millisecond))
			require.Equal(t, 1, monitoringFairWaiters(t, db), "automatic management work must survive the old one-second queue cutoff")
			require.Zero(t, calls.Load())
			var waiting string
			require.NoError(t, db.QueryRowContext(ctx, `SELECT extra::text FROM accounts WHERE id=$1`, a.ID).Scan(&waiting))
			require.True(t, before == waiting, "waiting must not publish a failure, fresh health or new quota")
			require.NoError(t, budget.Release(ctx, held, service.MonitoringProbeTokenUsage{}))
			node.wait()
			require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
			require.Equal(t, want, calls.Load())
			var valid bool
			if channel == "cn" {
				require.NoError(t, db.QueryRowContext(ctx, `SELECT (extra->>'deepseek_balance')::numeric=10 AND extra->>'manual_note'='preserved'
 AND status='active' AND schedulable FROM accounts WHERE id=$1`, a.ID).Scan(&valid))
			} else {
				require.NoError(t, db.QueryRowContext(ctx, `SELECT extra->$2->>'status'='ok' AND extra->>'manual_note'='preserved'
 AND status='active' AND schedulable FROM accounts WHERE id=$1`, a.ID, snapshotKey).Scan(&valid))
			}
			require.True(t, valid, "the original parser and persistence must complete, not merely return HTTP 200")
			summary, err := budget.Summary(ctx)
			require.NoError(t, err)
			require.Equal(t, want+1, summary.DayUsed, "one held fixture admission plus only the native physical requests")
			require.Zero(t, summary.DayTokens)
			require.Zero(t, summary.UsageReported)
			require.Zero(t, summary.UsageUnknown)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.ActiveRequests)
			require.Zero(t, monitoringFairWaiters(t, db))
			var downstream int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
			require.Zero(t, downstream)
			require.Zero(t, invalid.Load())
			t.Log("native automatic management process preserved evidence while waiting beyond one second, completed its original reader after release, retained manual settings and settled only physical management usage")
		})
	}
}

func TestMonitoringProbeBudgetIndependentProcessesConcurrency(t *testing.T) {
	for _, scope := range []string{"global", "site", "key", "reserve"} {
		t.Run(scope, func(t *testing.T) {
			db, _ := newBillingAuditDatabase(t)
			repo := NewMonitoringProbeBudgetRepository(db)
			policy := monitoringBudgetPolicy()
			switch scope {
			case "global":
				policy.Concurrency = 4
			case "site":
				policy.SiteConcurrency = 4
			case "key":
				policy.KeyConcurrency = 4
			case "reserve":
				policy.Concurrency, policy.RecoveryReservePercent = 5, 20
			}
			_, err := repo.SaveSettings(t.Context(), policy)
			require.NoError(t, err)
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			var calls, generations, active, maximum atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method == http.MethodPost {
					generations.Add(1)
				}
				current := active.Add(1)
				defer active.Add(-1)
				for previous := maximum.Load(); current > previous && !maximum.CompareAndSwap(previous, current); previous = maximum.Load() {
				}
				select {
				case <-gate:
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`)
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(server.Close)
			t.Cleanup(release)
			replies := make(chan monitoringBudgetNodeReply, 100)
			command := monitoringBudgetNodeCommand{DSN: monitoringBudgetNodeDSN(t, db), Site: server.URL,
				Path: "/v1/responses", Method: http.MethodPost, Requests: 50,
				Header: http.Header{"Authorization": []string{"Bearer fixture-shared-key"}}}
			first := startMonitoringBudgetNode(t, command, replies)
			command.Header = http.Header{"X-Api-Key": []string{"fixture-shared-key"}}
			command.Method, command.Path = http.MethodGet, "/balance"
			second := startMonitoringBudgetNode(t, command, replies)
			require.NotEqual(t, first.pid, second.pid)
			denial := monitoringBudgetNodeReply{Reason: "concurrency_limit", Scope: scope}
			if scope == "reserve" {
				denial.Reason, denial.Scope = "recovery_reserve", "global"
			}
			for range 96 {
				reply := receiveMonitoringBudgetReply(t, replies)
				require.Equal(t, denial, reply)
			}
			require.EqualValues(t, 4, calls.Load())
			require.EqualValues(t, 4, maximum.Load())
			command.Requests, command.Recovery = 1, true
			recovery := startMonitoringBudgetNode(t, command, replies)
			expected := int64(4)
			if scope == "reserve" {
				expected = 5
				require.Eventually(t, func() bool { return calls.Load() == expected }, 5*time.Second, 5*time.Millisecond)
				denial.Reason = "concurrency_limit"
				hardCap := startMonitoringBudgetNode(t, command, replies)
				require.Equal(t, denial, receiveMonitoringBudgetReply(t, replies))
				hardCap.wait()
			} else {
				require.Equal(t, denial, receiveMonitoringBudgetReply(t, replies), "recovery must not bypass any hard limit")
				recovery.wait()
			}
			summary, err := repo.Summary(t.Context())
			require.NoError(t, err)
			require.EqualValues(t, expected, summary.ActiveRequests)
			require.EqualValues(t, 4, summary.ActiveRegular)
			require.EqualValues(t, generations.Load(), summary.UsagePending)
			require.EqualValues(t, expected, summary.DayUsed)
			require.EqualValues(t, 4, summary.DayRegular)
			release()
			for range expected {
				require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, receiveMonitoringBudgetReply(t, replies))
			}
			first.wait()
			second.wait()
			recovery.wait()
			summary, err = repo.Summary(t.Context())
			require.NoError(t, err)
			require.Zero(t, summary.ActiveRequests)
			require.Zero(t, summary.UsagePending)
			require.Zero(t, summary.UsageUnknown)
			require.EqualValues(t, 7*generations.Load(), summary.DayTokens)
			require.EqualValues(t, generations.Load(), summary.UsageReported)
			require.EqualValues(t, expected, calls.Load(), "denied work must not reach the upstream")
			require.EqualValues(t, expected, maximum.Load())
		})
	}
}

func TestMonitoringProbeBudgetIndependentProcessesTokenAndRecovery(t *testing.T) {
	db, _ := newBillingAuditDatabase(t)
	repo := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.TokensPerDay = 7
	_, err := repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	var calls atomic.Int64
	entered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/v1/cancel/responses" {
			entered <- struct{}{}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`)
	}))
	t.Cleanup(server.Close)
	command := monitoringBudgetNodeCommand{DSN: monitoringBudgetNodeDSN(t, db), Site: server.URL,
		Path: "/v1/responses", Method: http.MethodPost, Requests: 1,
		Header: http.Header{"Authorization": []string{"Bearer fixture-shared-key"}}}
	replies := make(chan monitoringBudgetNodeReply, 1)
	run := func() monitoringBudgetNodeReply {
		t.Helper()
		node := startMonitoringBudgetNode(t, command, replies)
		reply := receiveMonitoringBudgetReply(t, replies)
		node.wait()
		return reply
	}
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, run())
	command.Header = http.Header{"X-Api-Key": []string{"fixture-shared-key"}}
	require.Equal(t, monitoringBudgetNodeReply{Reason: "token_limit", Scope: "global_day"}, run())
	require.EqualValues(t, 1, calls.Load())
	command.Method, command.Path = http.MethodGet, "/balance"
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, run(), "management calls remain available after token exhaustion")
	policy, err = repo.GetSettings(t.Context())
	require.NoError(t, err)
	policy.Enabled = false
	policy, err = repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	command.Method, command.Path = http.MethodPost, "/v1/responses"
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, run(), "observation-only mode must keep actual accounting")
	policy.Enabled = true
	policy, err = repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	require.Equal(t, monitoringBudgetNodeReply{Reason: "token_limit", Scope: "global_day"}, run(), "new processes must not reset completed usage")
	policy.TokensPerDay = 0
	_, err = repo.SaveSettings(t.Context(), policy)
	require.NoError(t, err)
	command.Path, command.TimeoutMillis = "/v1/cancel/responses", 2000
	node := startMonitoringBudgetNode(t, command, replies)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelable physical request did not reach the upstream")
	}
	require.Equal(t, monitoringBudgetNodeReply{Reason: "transport_error"}, receiveMonitoringBudgetReply(t, replies))
	node.wait()
	command.Path, command.TimeoutMillis = "/v1/responses", 0
	require.Equal(t, monitoringBudgetNodeReply{Status: http.StatusOK}, run(), "a different process can use the released slot")
	summary, err := repo.Summary(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 5, calls.Load())
	require.EqualValues(t, 5, summary.DayUsed)
	require.EqualValues(t, 21, summary.DayTokens)
	require.EqualValues(t, 3, summary.UsageReported)
	require.EqualValues(t, 1, summary.UsageUnknown, "canceled generation without usage is not free")
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	var rows int64
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM usage_logs`).Scan(&rows))
	require.Zero(t, rows, "monitoring accounting must not create downstream bills")
}

func TestMonitoringProbeBudgetNativeChannelsSharedKeyRealWindowRecovery(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 13
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size, "reuse only this isolated fixture's unused Redis database")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		keys, err := rdb.Keys(cleanup, leaderLockKeyPrefix+"upstream:billing:probe:leader*").Result()
		require.NoError(t, err)
		if len(keys) > 0 {
			require.NoError(t, rdb.Del(cleanup, keys...).Err())
		}
	})
	const key = "fixture-native-periodic-shared"
	var declarations, balances, heads, generations, unexpected atomic.Int64
	billing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer "+key {
			unexpected.Add(1)
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/v1/sub2api/billing":
			declarations.Add(1)
			_, _ = fmt.Fprintf(w, `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":0.03,"resolved_rate_multiplier":0.03,"peak_rate_enabled":false,"effective_rate_multiplier":0.03,"observed_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
		case "/v1/usage":
			balances.Add(1)
			_, _ = io.WriteString(w, `{"mode":"unrestricted","isValid":true,"remaining":12.34,"unit":"USD","balance":12.34}`)
		default:
			unexpected.Add(1)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(billing.Close)
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead && req.URL.Path == "/" && req.Header.Get("Authorization") == "" {
			heads.Add(1)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/tenant/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer "+key {
			unexpected.Add(1)
			http.Error(w, "unexpected fixture generation", http.StatusBadRequest)
			return
		}
		generations.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
	}))
	t.Cleanup(model.Close)
	settings := service.NewSettingService(NewSettingRepository(client), &config.Config{})
	require.NoError(t, settings.SetUpstreamBillingProbeSettings(ctx, &service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}))
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.KeyRequestsPerMinute = 2
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	credentials, err := json.Marshal(map[string]string{"api_key": key, "base_url": billing.URL})
	require.NoError(t, err)
	var accountID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra,rate_multiplier)
 VALUES('native-periodic-billing','openai','apikey','active',$1::jsonb,
 '{"upstream_billing_probe_enabled":true,"upstream_billing_rate_sync_enabled":false}'::jsonb,1) RETURNING id`, string(credentials)).Scan(&accountID))
	monitors := NewChannelMonitorRepository(client, db)
	m := v1ConfigSyncMonitor()
	m.Endpoint, m.APIKey, m.IntervalSeconds = "https://example.com/tenant/v1", key, 60
	m.BodyOverrideMode = service.MonitorBodyOverrideModeReplace
	require.NoError(t, monitors.Create(ctx, m))
	boundary := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	if time.Until(boundary) < 25*time.Second {
		boundary = boundary.Add(time.Minute)
	}
	waitMonitoringBudgetTime(t, boundary.Add(-20*time.Second))
	replies := make(chan monitoringBudgetNodeReply, 4)
	command := monitoringBudgetNodeCommand{Mode: "billing", DSN: monitoringBudgetNodeDSN(t, db),
		RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1}
	first := startMonitoringBudgetNode(t, command, replies)
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	first.wait()
	peer := startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, first.pid, peer.pid)
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	peer.wait()
	require.EqualValues(t, 1, declarations.Load())
	require.EqualValues(t, 1, balances.Load())
	var accountBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountBefore))
	var valid bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT extra#>>'{upstream_billing_probe,status}'='ok' AND rate_multiplier=1 FROM accounts WHERE id=$1`, accountID).Scan(&valid))
	require.True(t, valid, "the first native channel completed its real declaration/balance, without changing the account rate")
	// A fresh independent physical caller must still see the same completed
	// key counter, even when its endpoint/header representation differs.
	replica := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{DSN: command.DSN, Site: billing.URL,
		Path: "/v1/responses", Method: http.MethodPost, Header: http.Header{"X-Api-Key": {key}}, Requests: 1}, replies)
	require.Equal(t, monitoringBudgetNodeReply{Reason: "request_limit", Scope: "key_minute"}, receiveMonitoringBudgetReply(t, replies))
	replica.wait()
	waitMonitoringBudgetTime(t, boundary.Add(-5*time.Second))
	command = monitoringBudgetNodeCommand{Mode: "v1", DSN: command.DSN, Site: model.URL,
		Certificate: model.Certificate().Raw, Requests: 1, TimeoutMillis: 65000}
	v1 := startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, first.pid, v1.pid)
	require.Eventually(t, func() bool {
		var completed int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM channel_monitor_probe_claims WHERE monitor_id=$1 AND lease_id IS NULL
 AND next_due_at>$2 AND last_observation_revision IS NULL`, m.ID, boundary).Scan(&completed)
		return err == nil && completed == 1
	}, 3*time.Second, 5*time.Millisecond, "the deferred original V1 cycle must finish without creating an observation")
	require.Zero(t, heads.Load(), "the unauthenticated HEAD is still attributed to its configured final Key and must respect its exhausted budget")
	current, err := monitors.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Nil(t, current.LastCheckedAt, "a different native channel's shared-Key exhaustion is not a health observation")
	history, err := monitors.ListHistory(ctx, m.ID, "", 10)
	require.NoError(t, err)
	require.Empty(t, history)
	require.Zero(t, generations.Load(), "deferred V1 generation must not reach its upstream")
	command.TimeoutMillis = 62000
	v1Peer := startMonitoringBudgetNode(t, command, replies)
	require.NotEqual(t, v1.pid, v1Peer.pid)
	v1.wait()
	v1Peer.wait()
	for range 2 {
		require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	}
	require.False(t, time.Now().UTC().Before(boundary), "recovery must cross a real UTC boundary, not reset a process-local allowance")
	require.EqualValues(t, 1, heads.Load())
	require.EqualValues(t, 1, generations.Load(), "one of the original sixty-second timers recovers, without a duplicate peer generation")
	history, err = monitors.ListHistory(ctx, m.ID, "", 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, service.MonitorStatusOperational, history[0].Status)
	current, err = monitors.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.NotNil(t, current.LastCheckedAt)
	require.False(t, current.LastCheckedAt.Before(boundary))
	command.TimeoutMillis = 500
	restarted := startMonitoringBudgetNode(t, command, replies)
	restarted.wait()
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	require.EqualValues(t, 1, heads.Load())
	require.EqualValues(t, 1, generations.Load(), "a new process keeps the completed native cadence")
	var requests, tokens, keyRequests, keyWindows int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_day'),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_day'),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='key_minute' AND scope_hash=$1),
 (SELECT count(*) FROM monitoring_probe_budget_counters WHERE dimension='key_minute' AND scope_hash=$1)`, config.UpstreamKeyFingerprint(key)).Scan(&requests, &tokens, &keyRequests, &keyWindows))
	require.EqualValues(t, 4, requests, "two billing requests, one recovered V1 HEAD and exactly one model request")
	require.EqualValues(t, 7, tokens)
	require.EqualValues(t, 4, keyRequests)
	require.EqualValues(t, 2, keyWindows)
	var oldKeyRequests, newKeyRequests, siteRequests, siteScopes int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
 COALESCE(sum(used) FILTER (WHERE bucket_start<$2),0),COALESCE(sum(used) FILTER (WHERE bucket_start>=$2),0)
 FROM monitoring_probe_budget_counters WHERE dimension='key_minute' AND scope_hash=$1`, config.UpstreamKeyFingerprint(key), boundary).Scan(&oldKeyRequests, &newKeyRequests))
	require.EqualValues(t, 2, oldKeyRequests, "only the first native channel used this Key's original real-minute allowance")
	require.EqualValues(t, 2, newKeyRequests, "the recovered original HEAD/model pair uses the new real-minute allowance")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(sum(used),0),count(DISTINCT scope_hash)
 FROM monitoring_probe_budget_counters WHERE dimension='site_minute'`).Scan(&siteRequests, &siteScopes))
	require.EqualValues(t, 4, siteRequests)
	require.GreaterOrEqual(t, siteScopes, int64(2), "shared-Key accounting must span the native channels' different site scopes")
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.UsageUnknown)
	require.Zero(t, monitoringFairWaiters(t, db))
	var accountAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, accountID).Scan(&accountAfter))
	require.Equal(t, accountBefore, accountAfter, "V1 deferral/recovery must not rewrite the independent billing evidence or account configuration")
	var downstream int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs`).Scan(&downstream))
	require.Zero(t, downstream)
	require.Zero(t, unexpected.Load())
	t.Log("native billing and V1 shared one final Key across different sites and six processes; real minute recovery kept history honest, four physical requests, seven actual tokens, zero downstream bills")
}

func TestMonitoringProbeBudgetNativeChannelsGlobalTokenRealWindowRecovery(t *testing.T) {
	db, client := newBillingAuditDatabase(t)
	ctx := t.Context()
	options := *integrationRedis.Options()
	options.DB = 12
	rdb := redisclient.NewClient(&options)
	t.Cleanup(func() { _ = rdb.Close() })
	size, err := rdb.DBSize(ctx).Result()
	require.NoError(t, err)
	require.Zero(t, size, "native cross-channel fixture needs its own unused Redis database")
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rdb.FlushDB(cleanup).Err())
	})
	var heads, v1Calls, groupCalls, billingCalls, invalid atomic.Int64
	groupUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/tenant/v1/responses" || req.Header.Get("Authorization") != "Bearer fixture-global-group" {
			invalid.Add(1)
			http.Error(w, "unexpected fixture group request", http.StatusBadRequest)
			return
		}
		groupCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"<svg></svg>\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":3,\"total_tokens\":7}}}\n\n")
	}))
	t.Cleanup(groupUpstream.Close)
	v1Upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead && req.URL.Path == "/" && req.Header.Get("Authorization") == "" {
			heads.Add(1)
			return
		}
		if req.Method != http.MethodPost || req.URL.Path != "/tenant/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer fixture-global-v1" {
			invalid.Add(1)
			http.Error(w, "unexpected fixture V1 request", http.StatusBadRequest)
			return
		}
		v1Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`)
	}))
	t.Cleanup(v1Upstream.Close)
	management := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-global-management" {
			invalid.Add(1)
			http.Error(w, "unexpected fixture management request", http.StatusBadRequest)
			return
		}
		billingCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/v1/sub2api/billing":
			_, _ = fmt.Fprintf(w, `{"object":"sub2api.key_billing","schema_version":1,"billing_scope":"token","group_rate_multiplier":0.03,"resolved_rate_multiplier":0.03,"peak_rate_enabled":false,"effective_rate_multiplier":0.03,"observed_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
		case "/v1/usage":
			_, _ = io.WriteString(w, `{"mode":"unrestricted","isValid":true,"remaining":12.34,"unit":"USD","balance":12.34}`)
		default:
			invalid.Add(1)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(management.Close)
	settings := service.NewSettingService(NewSettingRepository(client), &config.Config{})
	require.NoError(t, settings.SetUpstreamBillingProbeSettings(ctx, &service.UpstreamBillingProbeSettings{Enabled: true, IntervalMinutes: 5}))
	require.NoError(t, NewSettingRepository(client).SetMultiple(ctx, map[string]string{
		service.SettingKeyChannelMonitorEnabled: "true", service.SettingKeyChannelMonitorMode: "v1"}))
	budget := NewMonitoringProbeBudgetRepository(db)
	policy := monitoringBudgetPolicy()
	policy.TokensPerMinute = 7
	_, err = budget.SaveSettings(ctx, policy)
	require.NoError(t, err)
	accounts := NewAccountRepository(client, db, nil)
	a := &service.Account{Name: "global-token-group", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 4,
		Credentials: map[string]any{"api_key": "fixture-global-group", "base_url": groupUpstream.URL + "/tenant/v1"}}
	require.NoError(t, accounts.Create(ctx, a))
	groups := NewGroupRepository(client, db)
	group := &service.Group{Name: "global-token-product", Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1}
	require.NoError(t, groups.Create(ctx, group))
	_, err = db.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, a.ID, group.ID)
	require.NoError(t, err)
	var accountBefore string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, a.ID).Scan(&accountBefore))
	credentials, err := json.Marshal(map[string]string{"api_key": "fixture-global-management", "base_url": management.URL})
	require.NoError(t, err)
	var managementID int64
	err = db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,status,credentials,extra,rate_multiplier)
 VALUES('global-token-management','openai','apikey','active',$1::jsonb,
 '{"upstream_billing_probe_enabled":true,"upstream_billing_rate_sync_enabled":false}'::jsonb,1) RETURNING id`, string(credentials)).Scan(&managementID)
	require.NoError(t, err)
	nominal := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	plans := NewPelicanGroupTestRepository(db)
	plan, err := plans.CreatePlan(ctx, &service.PelicanGroupTestPlan{GroupID: group.ID, ModelID: "model-fixture", Enabled: true,
		CronExpression: "* * * * *", NextRunAt: &nominal,
		PelicanConfig: &service.PelicanTestConfig{QuestionKind: "pelican", Prompt: "draw a pelican", ParallelCount: 1, ModelID: "model-fixture"}})
	require.NoError(t, err)
	monitors := NewChannelMonitorRepository(client, db)
	m := v1ConfigSyncMonitor()
	m.Endpoint, m.APIKey, m.IntervalSeconds = "https://example.com/tenant/v1", "fixture-global-v1", 60
	m.BodyOverrideMode = service.MonitorBodyOverrideModeReplace
	require.NoError(t, monitors.Create(ctx, m))
	boundary := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	if time.Until(boundary) < 25*time.Second {
		boundary = boundary.Add(time.Minute)
	}
	waitMonitoringBudgetTime(t, boundary.Add(-20*time.Second))
	replies := make(chan monitoringBudgetNodeReply, 4)
	dsn := monitoringBudgetNodeDSN(t, db)
	v1Command := monitoringBudgetNodeCommand{Mode: "v1", DSN: dsn, Site: v1Upstream.URL,
		Certificate: v1Upstream.Certificate().Raw, Requests: 1, TimeoutMillis: 65000}
	v1 := startMonitoringBudgetNode(t, v1Command, replies)
	require.Eventually(t, func() bool {
		history, err := monitors.ListHistory(ctx, m.ID, "", 10)
		return err == nil && len(history) == 1
	}, 5*time.Second, 5*time.Millisecond)
	prior, err := monitors.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.NotNil(t, prior.LastCheckedAt)
	require.EqualValues(t, 1, v1Calls.Load())
	// Token exhaustion applies across unrelated credentials/sites, but must
	// not close the original non-generation management channel.
	billing := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{Mode: "billing", DSN: dsn,
		RedisAddress: options.Addr, RedisDB: options.DB, Requests: 1}, replies)
	require.NotEqual(t, v1.pid, billing.pid)
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	billing.wait()
	require.EqualValues(t, 2, billingCalls.Load())
	var managementValid bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT extra#>>'{upstream_billing_probe,status}'='ok' AND rate_multiplier=1
 FROM accounts WHERE id=$1`, managementID).Scan(&managementValid))
	require.True(t, managementValid, "Token exhaustion must still permit a complete native billing observation, not just two HTTP sends")
	groupCommand := monitoringBudgetNodeCommand{Mode: "group", DSN: dsn, RedisAddress: options.Addr,
		RedisDB: options.DB, Requests: 1, Tick: time.Now().UTC()}
	for round := range 2 {
		if round == 1 {
			waitMonitoringBudgetTime(t, boundary.Add(150*time.Millisecond))
			groupCommand.Tick = time.Now().UTC()
		}
		left, right := startMonitoringBudgetNode(t, groupCommand, replies), startMonitoringBudgetNode(t, groupCommand, replies)
		require.NotEqual(t, left.pid, right.pid)
		for range 2 {
			require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
		}
		left.wait()
		right.wait()
		var total, deferred, succeeded int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE status='deferred'
 AND budget_deferral->>'reason'='token_limit' AND budget_deferral->>'scope'='global_minute'),
 count(*) FILTER(WHERE status='success') FROM pelican_group_test_results WHERE plan_id=$1`, plan.ID).Scan(&total, &deferred, &succeeded))
		require.Equal(t, round+1, total)
		require.Equal(t, 1, deferred, "the first local budget denial is preserved, not classified as a supplier failure")
		require.Equal(t, round, succeeded)
		require.EqualValues(t, round, groupCalls.Load())
		clone := startMonitoringBudgetNode(t, groupCommand, replies)
		clone.wait()
		require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
		require.EqualValues(t, round, groupCalls.Load(), "fresh process cannot replay the completed or locally deferred nominal round")
		probe := startMonitoringBudgetNode(t, monitoringBudgetNodeCommand{DSN: dsn, Site: groupUpstream.URL,
			Path: "/tenant/v1/responses", Method: http.MethodPost, Requests: 1,
			Header: http.Header{"Authorization": {"Bearer unrelated-final-fixture"}}}, replies)
		require.Equal(t, monitoringBudgetNodeReply{Reason: "token_limit", Scope: "global_minute"}, receiveMonitoringBudgetReply(t, replies))
		probe.wait()
	}
	v1.wait()
	require.Equal(t, http.StatusOK, receiveMonitoringBudgetReply(t, replies).Status)
	require.EqualValues(t, 2, heads.Load(), "the original next V1 cycle may ping without fabricating generated Token usage")
	require.EqualValues(t, 1, v1Calls.Load(), "the second native channel filled the new global Token window before V1's next generation")
	history, err := monitors.ListHistory(ctx, m.ID, "", 10)
	require.NoError(t, err)
	require.Len(t, history, 1)
	current, err := monitors.GetByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, prior.LastCheckedAt, current.LastCheckedAt, "a local global-token deferral never refreshes V1 health")
	var oldTokens, newTokens, requests, tokens, downstream, leases, pendingPlans int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start<$1),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_minute' AND bucket_start>=$1),
 (SELECT COALESCE(sum(used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_day'),
 (SELECT COALESCE(sum(tokens_used),0) FROM monitoring_probe_budget_counters WHERE dimension='global_day'),
 (SELECT count(*) FROM usage_logs),
 (SELECT count(*) FROM monitoring_probe_budget_leases WHERE released_at IS NULL),
 (SELECT count(*) FROM pelican_group_test_plans WHERE running_until IS NOT NULL)`, boundary).Scan(&oldTokens, &newTokens, &requests, &tokens, &downstream, &leases, &pendingPlans))
	require.EqualValues(t, 7, oldTokens)
	require.EqualValues(t, 7, newTokens)
	require.EqualValues(t, 6, requests, "V1 HEAD/model, two management calls, recovered group model and V1's next HEAD")
	require.EqualValues(t, 14, tokens)
	require.Zero(t, downstream)
	require.Zero(t, leases)
	require.Zero(t, pendingPlans)
	var groupResults int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM pelican_group_test_results WHERE plan_id=$1`, plan.ID).Scan(&groupResults))
	require.Equal(t, 2, groupResults, "overlapping and rebuilt native executors must not add duplicate deferred or successful rounds")
	summary, err := budget.Summary(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, summary.UsageReported)
	require.Zero(t, summary.UsageUnknown)
	require.Zero(t, summary.UsagePending)
	require.Zero(t, summary.ActiveRequests)
	require.Zero(t, monitoringFairWaiters(t, db))
	var accountAfter string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT row_to_json(a)::text FROM accounts a WHERE id=$1`, a.ID).Scan(&accountAfter))
	require.Equal(t, accountBefore, accountAfter)
	active, err := NewConcurrencyCache(rdb, 1, 60).GetAccountConcurrency(ctx, a.ID)
	require.NoError(t, err)
	require.Zero(t, active)
	require.Zero(t, invalid.Load())
	t.Log("native V1/group/billing crossed two real UTC Token windows on independent sites/Keys: six physical requests, fourteen actual tokens, local deferrals never renewed health, no duplicate nominal rounds or downstream charges")
}
