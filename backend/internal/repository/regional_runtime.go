package repository

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/regional"
	"github.com/Wei-Shaw/sub2api/internal/regional/control"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/regional/video"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// The provisioned membership describes the complete primary deployment epoch.
// Revoking its old Redis identity is required before any regional grant.
type RegionalConcurrencyRuntimeConfig struct {
	Cutover                *RegionalCutoverConfig
	Mode                   string
	Region                 string
	Instance               string
	Epoch                  string
	PrimaryInstances       []string
	LegacyRedisUser        string
	Listen                 string
	Endpoint               string
	CAFile                 string
	CertFile               string
	KeyFile                string
	ServerPin              string
	Scope                  control.Scope
	Targets                []RegionalSlotTarget
	DrainAccountOperations []string `json:",omitempty"`
	LifetimeSeconds        int
	VideoForward           *video.ForwardConfig
}

func readRegionalConcurrencyConfig(path string) (RegionalConcurrencyRuntimeConfig, error) {
	var c RegionalConcurrencyRuntimeConfig
	f, err := os.Open(path)
	if err != nil {
		return c, errors.New("cannot open regional concurrency config")
	}
	defer func() { _ = f.Close() }()
	d := json.NewDecoder(io.LimitReader(f, 65537))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return c, errors.New("invalid regional concurrency config")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return c, errors.New("trailing regional concurrency config")
	}
	if c.Mode != "primary" && c.Mode != "regional" {
		return c, errors.New("regional concurrency mode must be primary or regional")
	}
	if c.Instance == "" || len(c.Instance) > 128 || c.Epoch == "" || len(c.Epoch) > 128 {
		return c, errors.New("regional concurrency instance and epoch required")
	}
	if c.Mode == "regional" && c.Region == "" {
		return c, errors.New("regional concurrency region required")
	}
	if c.Mode == "primary" && (len(c.PrimaryInstances) == 0 || c.LegacyRedisUser == "") {
		return c, errors.New("regional grants require expected primary instances and revoked legacy Redis user")
	}
	drains := make(map[string]bool, len(c.DrainAccountOperations))
	for _, id := range c.DrainAccountOperations {
		if c.Mode != "regional" || id == "" || len(id) > 128 || strings.TrimSpace(id) != id || drains[id] {
			return c, errors.New("invalid regional account drain operation")
		}
		drains[id] = true
	}
	seen := map[string]bool{}
	for _, id := range c.PrimaryInstances {
		if id == "" || len(id) > 128 || seen[id] {
			return c, errors.New("invalid primary membership")
		}
		seen[id] = true
	}
	if c.Mode == "primary" && !seen[c.Instance] {
		return c, errors.New("current primary absent from epoch membership")
	}
	return c, nil
}
func provideRegionalConcurrencyCache(base service.ConcurrencyCache, rdb *redis.Client, db *sql.DB, cfg *config.Config) (service.ConcurrencyCache, error) {
	c, err := readRegionalConcurrencyConfig(cfg.Runtime.RegionalConcurrencyFile)
	if err != nil {
		return nil, err
	}
	if c.Mode == "primary" && cfg.Runtime.Role == config.RuntimeRoleGateway {
		return nil, errors.New("primary concurrency authority requires full runtime role")
	}
	if c.Mode == "regional" && c.Endpoint == "" {
		return nil, errors.New("regional concurrency requires broker endpoint")
	}
	if db == nil {
		return nil, errors.New("regional concurrency database required")
	}
	var p *slots.Primary
	var l *slots.Local
	var accounts map[int64]bool
	if c.Mode == "primary" {
		p = NewRegionalSlotAuthority(db)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := p.PublishUpstreamPolicy(ctx, cfg.Gateway.UpstreamKeyConcurrency)
		cancel()
		if err != nil {
			return nil, errors.New("regional upstream key policy unavailable or conflicting")
		}
		p.GrantGuard = regionalGrantGuard(rdb, c)
	} else {
		if cfg.Runtime.Role != config.RuntimeRoleGateway || cfg.Runtime.RegionalAuthFile == "" || cfg.Runtime.RegionalSchedulerFile == "" {
			return nil, errors.New("regional slots require gateway local authentication and scheduler")
		}
		accounts, err = service.RegionalSubscriberAccounts(cfg, c.Region)
		if err != nil {
			return nil, err
		}
		for _, target := range c.Targets {
			if target.Resource.Kind == "account" && !accounts[target.Resource.ID] {
				return nil, errors.New("regional slot target outside scheduler assignment")
			}
		}
		l = &slots.Local{DB: db, Region: c.Region}
	}
	value, err := NewRegionalConcurrencyCache(base, p, l)
	if err != nil {
		return nil, err
	}
	cache, ok := value.(*regionalConcurrencyCache)
	if !ok {
		return nil, errors.New("regional concurrency provider type mismatch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cache.runtimeConfig = &c
	cache.subscriberAccounts = accounts
	// Do not let normal replay run before rejecting a conflicting withdrawal.
	for _, id := range c.DrainAccountOperations {
		if _, _, err = cache.readAccountDrain(ctx, db, id); err != nil {
			return nil, errors.New("account drain requires an original operation outside the current assignment")
		}
	}
	if _, err = db.ExecContext(ctx, "INSERT INTO regional_runtime_members(epoch,instance_id,role) VALUES($1,$2,$3) ON CONFLICT(epoch,instance_id) DO UPDATE SET heartbeat_at=clock_timestamp(),role=EXCLUDED.role", c.Epoch, c.Instance, c.Mode); err != nil {
		return nil, err
	}
	if err := cache.prepareControl(); err != nil {
		return nil, err
	}
	return cache, nil
}

// TTL expiry does not prove an old request stopped. Require identity revocation,
// disconnection and complete drained namespaces before issuing regional grants.
func regionalGrantGuard(rdb *redis.Client, c RegionalConcurrencyRuntimeConfig) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		if err := verifyRegionalCutover(ctx, tx, c); err != nil {
			return err
		}
		return regionalLegacyGuard(rdb, c)(ctx, tx)
	}
}
func regionalLegacyGuard(rdb *redis.Client, c RegionalConcurrencyRuntimeConfig) func(context.Context, *sql.Tx) error {
	return func(ctx context.Context, tx *sql.Tx) error {
		user, err := rdb.Do(ctx, "ACL", "GETUSER", c.LegacyRedisUser).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return errors.New("legacy Redis revocation cannot be verified")
		}
		if user != nil {
			off := false
			switch data := user.(type) {
			case []any:
				for i := 0; i+1 < len(data); i += 2 {
					if data[i] == "flags" {
						if flags, ok := data[i+1].([]any); ok {
							for _, flag := range flags {
								if flag == "off" {
									off = true
								}
							}
						}
					}
				}
			case map[any]any:
				if flags, ok := data["flags"].([]any); ok {
					for _, flag := range flags {
						if flag == "off" {
							off = true
						}
					}
				}
			}
			if !off {
				return errors.New("legacy Redis admission identity still enabled or unrecognized")
			}
		}
		clients, err := rdb.ClientList(ctx).Result()
		if err != nil {
			return err
		}
		for _, line := range strings.Split(clients, string(rune(10))) {
			for _, field := range strings.Fields(line) {
				if field == "user="+c.LegacyRedisUser {
					return errors.New("legacy Redis clients remain connected")
				}
			}
		}
		for _, pattern := range []string{accountSlotKeyPrefix + "*", userSlotKeyPrefix + "*", apiKeySlotKeyPrefix + "*", liveAccountSlotKeyPrefix + "*", liveUserSlotKeyPrefix + "*", liveAPIKeySlotKeyPrefix + "*", upstreamKeySlotKeyPrefix + "*"} {
			var cursor uint64
			for {
				keys, next, err := rdb.Scan(ctx, cursor, pattern, 100).Result()
				if err != nil {
					return err
				}
				for _, key := range keys {
					n, err := rdb.ZCard(ctx, key).Result()
					if err != nil {
						return err
					}
					if n != 0 {
						return errors.New("legacy concurrency namespace is not drained")
					}
				}
				cursor = next
				if cursor == 0 {
					break
				}
			}
		}
		for _, id := range c.PrimaryInstances {
			var ready bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM regional_runtime_members WHERE epoch=$1 AND instance_id=$2 AND role='primary' AND heartbeat_at>clock_timestamp()-interval '30 seconds')", c.Epoch, id).Scan(&ready); err != nil {
				return err
			}
			if !ready {
				return errors.New("primary epoch membership is incomplete or stale")
			}
		}
		return nil
	}
}

type RegionalSlotTarget struct {
	Resource slots.Resource
	Capacity int
}

// Check the original operation at startup, before contacting the authority,
// and again under its queue lock. No local connection is held across an RPC.
func (c *regionalConcurrencyCache) readAccountDrain(ctx context.Context, q sqlQueryer, id string) (slots.Grant, bool, error) {
	var op, state string
	var raw []byte
	if err := scanSingleRow(ctx, q, `SELECT operation,state,payload FROM regional_broker_operations
 WHERE operation_id=$1 AND operation IN ('slots/issue','slots/renew') AND state IN ('pending','installed') FOR UPDATE`, []any{id}, &op, &state, &raw); err != nil {
		return slots.Grant{}, false, err
	}
	var g slots.Grant
	if c.local == nil || c.subscriberAccounts == nil || json.Unmarshal(raw, &g) != nil || g.Validate() != nil ||
		g.Region != c.local.Region || g.Resource.Kind != "account" || (op == "slots/issue") != (g.Revision == 1) ||
		c.subscriberAccounts[g.Resource.ID] || c.local.Targets[g.Resource] != 0 {
		return slots.Grant{}, false, slots.ErrConflict
	}
	return g, state == "pending", nil
}

// The database/sql cancellation goroutine may win the race to Rollback.
// Use a dedicated connection so closing it joins the driver rollback even
// when a second Rollback already reports ErrTxDone. Never span a peer RPC.
func (c *regionalConcurrencyCache) beginRuntimeTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, func(), error) {
	conn, err := c.database().Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return tx, func() {
		_ = tx.Rollback()
		_ = conn.Close()
	}, nil
}

func (c *regionalConcurrencyCache) recordAccountDrain(ctx context.Context, id string, g slots.Grant) error {
	tx, finish, err := c.beginRuntimeTx(ctx, nil)
	if err != nil {
		return err
	}
	defer finish()
	locked, pending, err := c.readAccountDrain(ctx, tx, id)
	if err != nil {
		return err
	}
	if !g.SameVersion(locked) {
		return slots.ErrConflict
	}
	if err = c.local.RecordAccountDrainTx(ctx, tx, g, pending); err != nil {
		return err
	}
	if pending {
		if _, err = tx.ExecContext(ctx, `UPDATE regional_broker_operations SET state='installed' WHERE operation_id=$1`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// A successful drain acknowledgement is not a return receipt: persist the
// exact version first, then let Local.Close recheck holders and Live media.
func (c *regionalConcurrencyCache) reconcileAccountDrain(ctx context.Context, id string) error {
	if c.local == nil || c.brokerClient == nil || c.local.Targets == nil {
		return slots.ErrConflict
	}
	// Never charge a network round trip against a SQL lock-wait deadline.
	const phase = 2 * time.Second
	lookup, readDone := context.WithTimeout(ctx, phase)
	g, _, err := c.readAccountDrain(lookup, c.local.DB, id)
	readDone()
	if err != nil {
		return err
	}
	confirm, cancel := context.WithTimeout(ctx, phase)
	err = c.brokerClient.ConfirmAccountDrain(confirm, g)
	cancel()
	if err != nil {
		return err
	}
	record, recorded := context.WithTimeout(ctx, phase)
	err = c.recordAccountDrain(record, id, g)
	recorded()
	if err != nil {
		return err
	}
	check, checked := context.WithTimeout(ctx, phase)
	receipt, err := c.local.Close(check, g.LeaseID)
	checked()
	if err != nil {
		return err
	}
	if receipt.Revision != g.Revision {
		return slots.ErrConflict
	}
	send, sent := context.WithTimeout(ctx, phase)
	defer sent()
	return c.brokerClient.CloseSlots(send, receipt)
}

func (c *regionalConcurrencyCache) RunRegionalRuntime(ctx context.Context) {
	if c.runtimeConfig == nil {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		stop()
		workers.Wait()
		if c.brokerClient != nil {
			c.brokerClient.Close()
		}
	}()
	fail := func() {
		c.runtimeFailed.Store(true)
		stop()
	}
	if c.videoForwarder != nil {
		workers.Go(func() {
			if err := c.videoForwarder.Run(ctx, fail); err != nil {
				slog.Error("regional video forwarding listener stopped", "grace_expired", errors.Is(err, context.DeadlineExceeded))
			}
		})
	}
	if c.controlServer != nil {
		workers.Go(func() {
			if err := regional.ServeTLS(ctx, c.controlServer, c.controlListener, 10*time.Second, fail); err != nil {
				slog.Error("regional control listener stopped", "grace_expired", errors.Is(err, context.DeadlineExceeded))
			}
		})
	}
	// A slow return must not delay grant renewal, media recovery or the
	// heartbeat. Stop the one optional worker before closing its client.
	if len(c.runtimeConfig.DrainAccountOperations) > 0 {
		workers.Go(func() {
			drains := append([]string(nil), c.runtimeConfig.DrainAccountOperations...)
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			for ctx.Err() == nil && !c.runtimeFailed.Load() {
				id := drains[0]
				if err := c.reconcileAccountDrain(ctx, id); err != nil {
					// A missing authority record must not starve other returns.
					copy(drains, drains[1:])
					drains[len(drains)-1] = id
					if ctx.Err() == nil {
						slog.Warn("regional account drain awaiting confirmation", "remaining", len(drains))
					}
				} else {
					drains = drains[1:]
					if len(drains) == 0 {
						return
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		cycle, cancel := context.WithTimeout(ctx, 20*time.Second)
		if c.hasAsyncVideoDirectory() {
			if err := c.pruneCompletedAsyncVideoTasks(cycle); err != nil {
				slog.Warn("regional completed video directory not pruned")
			}
		}
		if c.videoForwarder != nil {
			if err := c.refreshAsyncVideoDirectory(cycle); err != nil {
				slog.Warn("regional video peer directories not refreshed")
			}
		}
		if c.broker != nil {
			snapshot, err := c.brokerClient.UpstreamPolicy(cycle)
			if err == nil {
				err = c.local.InstallUpstreamPolicy(cycle, snapshot)
			}
			if err != nil {
				slog.Warn("regional upstream key policy not refreshed")
			}
			for _, target := range c.runtimeConfig.Targets {
				if err := c.broker.EnsureSlots(cycle, target.Resource, target.Capacity, time.Duration(c.runtimeConfig.LifetimeSeconds)*time.Second); err != nil {
					slog.Warn("regional slot target not ready")
				}
			}
			if err := c.broker.RunOnce(cycle); err != nil {
				slog.Warn("regional broker has unconfirmed operations")
			}
			if c.videoForwarder == nil {
				if err := c.refreshAsyncVideoDirectory(cycle); err != nil {
					slog.Warn("regional video directory not refreshed")
				}
			}
		}
		if c.runtimeFailed.Load() {
			cancel()
			return
		}
		_, _ = c.database().ExecContext(cycle, "UPDATE regional_runtime_members SET heartbeat_at=clock_timestamp() WHERE epoch=$1 AND instance_id=$2", c.runtimeConfig.Epoch, c.runtimeConfig.Instance)
		cancel()
		// Both authorities can own media. Do not spend the broker/heartbeat
		// budget or keep one blocked receipt at the head of every batch.
		recovery, stopRecovery := context.WithTimeout(ctx, 2*time.Second)
		if err := c.recoverLiveMedia(recovery); err != nil && ctx.Err() == nil {
			slog.Warn("regional live media confirmation pending")
		}
		stopRecovery()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func (c *regionalConcurrencyCache) prepareControl() error {
	cfg := c.runtimeConfig
	if cfg.Listen == "" && cfg.Endpoint == "" {
		return c.prepareVideoForwarding()
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return errors.New("regional control CA unavailable")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("invalid regional control CA")
	}
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return errors.New("regional control identity unavailable")
	}
	if c.primary != nil {
		if cfg.Listen == "" || cfg.Endpoint != "" {
			return errors.New("primary requires control listen address")
		}
		slotsHandler, err := control.NewSlotsHandler(cfg.Scope, c.primary)
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return errors.New("regional control listener unavailable")
		}
		c.controlListener = listener
		slotsHandler.VideoDirectory = c.exchangeAsyncVideoDirectory
		handler := c.withFundsControl(slotsHandler)
		c.controlServer = &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}}
	} else {
		drainOnly := len(cfg.DrainAccountOperations) > 0 && c.subscriberAccounts != nil && len(c.subscriberAccounts) == 0
		if c.local == nil || c.local.Region != cfg.Region || cfg.Endpoint == "" || cfg.Listen != "" || (len(cfg.Targets) == 0 && !drainOnly) || cfg.LifetimeSeconds < 30 || cfg.LifetimeSeconds > 3600 {
			return errors.New("regional broker endpoint and bounded targets required")
		}
		targets := make(map[slots.Resource]int, len(cfg.Targets))
		seen := make(map[slots.Resource]bool, len(cfg.Targets))
		for _, target := range cfg.Targets {
			if err := target.Resource.Validate(); err != nil {
				return err
			}
			// SQL budgets are unique by kind and numeric ID, even if a stale
			// upstream key assignment names a different fingerprint.
			id := slots.Resource{Kind: target.Resource.Kind, ID: target.Resource.ID}
			if target.Capacity <= 0 || target.Capacity > math.MaxInt32 || seen[id] {
				return errors.New("invalid regional broker target")
			}
			seen[id] = true
			targets[target.Resource] = target.Capacity
		}
		client, err := control.NewClient(cfg.Endpoint, roots, cert, cfg.ServerPin)
		if err != nil {
			return err
		}
		c.local.Targets = targets
		c.brokerClient = client
		c.broker = &control.Broker{DB: c.local.DB, Slots: c.local, Remote: client}
	}
	if err := c.prepareVideoForwarding(); err != nil {
		if c.controlListener != nil {
			_ = c.controlListener.Close()
		}
		if c.brokerClient != nil {
			c.brokerClient.Close()
		}
		return err
	}
	return nil
}
