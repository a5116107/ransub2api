package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/qualityqueue"
)

const quality5xxSource = "upstream_5xx"
const quality5xxPendingKey = qualityqueue.PendingKey

type qualityProbeContextKey struct{}

// Redis bridges request-serving replicas and the existing singleton test worker.
// Only account IDs enter this bounded, coalescing queue; never upstream bodies.
type quality5xxImmediateRepository interface {
	ApplyQuality5xx(context.Context, int64) error
}

type availabilityFaultRepository interface {
	ApplyAvailabilityFault(context.Context, int64) error
}

// Optional only for a send whose final HTTP credential and returned request
// were both confirmed. Other adapters keep the account-wide fault boundary.
type managedAvailabilityFaultRepository interface {
	ApplyManagedAvailabilityFault(context.Context, *Account, bool) error
}

type availabilityFaultSourceKey struct{}
type availabilityReadFaultKey struct{}
type availabilityReadFaultTrackerKey struct{}

// Each physical send has its own marker and confirmed response scope: a late
// read from an earlier response must not affect a later repair attempt.
type availabilityReadFault struct {
	observed atomic.Bool
	source   atomic.Pointer[availabilityFaultSource]
}

type availabilityReadFaultTracker struct {
	current atomic.Pointer[availabilityReadFault]
}

func (t *availabilityReadFaultTracker) incompleteContext(ctx context.Context) (context.Context, bool) {
	current := t.current.Load()
	if current == nil {
		return availabilityFaultWithoutSource(ctx), false
	}
	return context.WithValue(ctx, availabilityFaultSourceKey{}, current.source.Load()), current.observed.Load()
}

func (t *availabilityReadFaultTracker) observeIncomplete(ctx context.Context, limiter *RateLimitService, account *Account) {
	faultCtx, observed := t.incompleteContext(ctx)
	if !observed {
		limiter.observeAvailabilityIncomplete(faultCtx, account, false)
	}
}

type availabilityFaultSource struct {
	accountID   int64
	parentRoute [32]byte
	scope       string
	digest      [32]byte
	confirmed   bool
}

func availabilityFaultRequestDigest(req *http.Request) ([32]byte, bool) {
	if req == nil || req.URL == nil {
		return [32]byte{}, false
	}
	authorization, valid := availabilitySingleAuthorization(req)
	if !valid {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(req.Method + "\x00" + req.URL.String() + "\x00" + req.Host + "\x00" + authorization)), true
}

func availabilityFaultWithoutSource(ctx context.Context) context.Context {
	return context.WithValue(ctx, availabilityFaultSourceKey{}, (*availabilityFaultSource)(nil))
}

func availabilityFaultResponseContext(ctx context.Context, response *http.Response) context.Context {
	source, ok := ctx.Value(availabilityFaultSourceKey{}).(*availabilityFaultSource)
	if !ok || source == nil {
		return ctx
	}
	if response != nil && response.Request != nil && response.Request.Response == nil && response.Request.Context().Value(openAIResponseSyntheticRequestKey{}) != true {
		if digest, valid := availabilityFaultRequestDigest(response.Request); valid && digest == source.digest {
			confirmed := *source
			confirmed.confirmed = true
			return context.WithValue(ctx, availabilityFaultSourceKey{}, &confirmed)
		}
	}
	return availabilityFaultWithoutSource(ctx)
}

func availabilityFaultConnection(ctx context.Context, account *Account) bool {
	source, ok := ctx.Value(availabilityFaultSourceKey{}).(*availabilityFaultSource)
	return ok && source != nil && source.confirmed && account != nil && account.AuthConnectionParentRoute != nil && source.accountID == account.ID &&
		source.parentRoute == *account.AuthConnectionParentRoute &&
		source.scope != "" && source.scope == AvailabilityConnectionScope(account)
}

func availabilityFaultIdentity(account *Account) *Account {
	identity := &Account{ID: account.ID, Type: account.Type, AuthConnectionID: account.AuthConnectionID, AuthConnectionRevision: account.AuthConnectionRevision}
	if account.AuthConnectionParentRoute != nil {
		route := *account.AuthConnectionParentRoute
		identity.AuthConnectionParentRoute = &route
	}
	return identity
}

type quality5xxTrigger struct {
	immediate    quality5xxImmediateRepository
	availability availabilityFaultRepository
	queue        qualityqueue.Queue
}

// TriggerFaultVersion is private execution evidence. Scheduled probes keep
// their own existing fault/episode policy, never a queue-derived generation.
func (p *ScheduledTestPlan) TriggerFaultVersion() *int64 {
	if p.TriggerSource != quality5xxSource {
		return nil
	}
	return &p.AvailabilityFaultVersion
}

func (s *ScheduledTestRunnerService) qualitySignalCurrent(plan *ScheduledTestPlan) bool {
	return plan.TriggerSource != quality5xxSource || plan.TriggerObservedAt == nil ||
		s.qualityTrigger.signalIsCurrent(plan.AccountID, *plan.TriggerObservedAt)
}

func (s *quality5xxTrigger) signalIsCurrent(accountID int64, observedAt time.Time) bool {
	if s == nil || s.queue == nil || accountID <= 0 {
		return true
	}
	score, err := s.queue.Score(context.Background(), accountID)
	if err != nil {
		// Redis loss must fail closed: an old successful probe must not release
		// quarantine when the fencing signal cannot be read.
		return false
	}
	return !score.After(observedAt)
}

func (s *quality5xxTrigger) Observe(ctx context.Context, account *Account, status int) {
	if s == nil || account == nil || account.ID <= 0 || (account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey) || ctx.Value(qualityProbeContextKey{}) != nil {
		return
	}
	if status < 500 || status > 599 {
		if s.availability != nil && (status == http.StatusUnauthorized || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests) {
			s.invalidateAvailability(ctx, account, status)
		}
		// The existing database due-time worker retests availability. Do not
		// enqueue a non-5xx response as a quality 5xx event.
		return
	}
	// Complete native account protection before retry/selection can continue.
	// This has no dependency on worker slots or a running probe's lease.
	if s.immediate != nil {
		actionCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		var err error
		if scoped, ok := s.immediate.(managedAvailabilityFaultRepository); ok && availabilityFaultConnection(ctx, account) {
			err = scoped.ApplyManagedAvailabilityFault(actionCtx, availabilityFaultIdentity(account), true)
			if err != nil {
				// A failed scoped transaction must not silently preserve a pass.
				slog.Warn("managed availability fence failed; applying account-wide protection", "account_id", account.ID)
				stop()
				actionCtx, stop = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				err = s.immediate.ApplyQuality5xx(actionCtx, account.ID)
			}
		} else {
			err = s.immediate.ApplyQuality5xx(actionCtx, account.ID)
		}
		stop()
		if err != nil {
			slog.Warn("quality 5xx immediate protection failed", "account_id", account.ID, "error", err)
		}
	}
	if s.queue == nil {
		return // The database due time remains the durable probe fallback.
	}
	enqueueCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 150*time.Millisecond)
	defer cancel()
	if err := s.queue.Enqueue(enqueueCtx, account.ID, time.Now()); err != nil {
		slog.Warn("quality 5xx trigger could not be queued", "account_id", account.ID)
	}
}

func (s *quality5xxTrigger) invalidateAvailability(ctx context.Context, account *Account, status int) {
	if s == nil || s.availability == nil || account == nil || account.ID <= 0 || (account.Type != AccountTypeOAuth && account.Type != AccountTypeAPIKey) || ctx.Value(qualityProbeContextKey{}) != nil {
		return
	}
	actionCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	var err error
	// A 429 can represent an entitlement shared by several grants. Preserve
	// the existing account-wide limit until independence is actually proven.
	if scoped, ok := s.availability.(managedAvailabilityFaultRepository); ok && status != http.StatusTooManyRequests && availabilityFaultConnection(ctx, account) {
		err = scoped.ApplyManagedAvailabilityFault(actionCtx, availabilityFaultIdentity(account), false)
		if err != nil {
			slog.Warn("managed availability fence failed; applying account-wide protection", "account_id", account.ID)
			stop()
			actionCtx, stop = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			err = s.availability.ApplyAvailabilityFault(actionCtx, account.ID)
		}
	} else {
		err = s.availability.ApplyAvailabilityFault(actionCtx, account.ID)
	}
	stop()
	if err != nil {
		slog.Warn("availability fault invalidation failed", "account_id", account.ID, "status", status, "error", err)
	}
}

func (s *ScheduledTestRunnerService) startQualityTriggers() {
	if s.qualityTrigger == nil || s.qualityTrigger.queue == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.triggerCancel = cancel
	s.triggerWG.Add(1)
	go func() {
		defer s.triggerWG.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var active sync.Map
		slots := make(chan struct{}, scheduledTestDefaultMaxWorkers)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			scanCtx, stop := context.WithTimeout(ctx, 2*time.Second)
			queue := s.qualityTrigger.queue
			pending, err := queue.Pending(scanCtx, time.Now().Add(-20*time.Minute))
			stop()
			if err != nil {
				continue
			}
			for _, entry := range pending {
				id := entry.AccountID
				if _, loaded := active.LoadOrStore(id, true); loaded {
					continue
				}
				select {
				case slots <- struct{}{}:
				default:
					active.Delete(id)
					continue
				}
				s.triggerWG.Add(1)
				go func(id int64, entry qualityqueue.Signal) {
					defer s.triggerWG.Done()
					defer func() { <-slots; active.Delete(id) }()
					runCtx, cancel := context.WithTimeout(ctx, 12*time.Minute)
					defer cancel()
					_ = s.runQualityTrigger(runCtx, entry)
				}(id, entry)
			}
		}
	}()
}

func (s *ScheduledTestRunnerService) runQualityTrigger(ctx context.Context, entry qualityqueue.Signal) error {
	if err := s.runQualityTriggeredAccount(ctx, entry.AccountID, entry.ObservedAt); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Do not remove a newer signal that arrived after queue expiry.
	return s.qualityTrigger.queue.Acknowledge(ctx, entry)
}

func (s *ScheduledTestRunnerService) runQualityTriggeredAccount(ctx context.Context, accountID int64, observedAt time.Time) error {
	plans, err := s.planRepo.ListByAccountID(ctx, accountID)
	if err != nil {
		return err
	}
	// runPelicanPlan authoritatively loads the account and respects its native
	// cooldown before claiming. Do not duplicate that read or create a new
	// account-wide quarantine here.
	for _, plan := range plans {
		if plan == nil || !plan.Enabled || !plan.PelicanConfig.TriggersOnUpstream5xx() {
			continue
		}
		plan.TriggerSource = quality5xxSource
		plan.TriggerObservedAt = &observedAt
		if qualitySignalCovered(plan, observedAt) {
			continue // An overlapping scheduled/event test already covered this signal.
		}
		if plan.RunningUntil != nil && plan.RunningUntil.After(time.Now()) {
			return fmt.Errorf("quality plan %d is still running", plan.ID)
		}
		if !s.runOnePlan(ctx, plan) {
			// A lost claim can mean an actual running test OR only a transient
			// advisory-lock conflict. Re-read before acknowledging this signal.
			current, err := s.planRepo.GetByID(ctx, plan.ID)
			if err != nil {
				return err
			}
			if current == nil || !current.Enabled || !current.PelicanConfig.TriggersOnUpstream5xx() {
				continue
			}
			if current.RunningUntil != nil && current.RunningUntil.After(time.Now()) {
				return fmt.Errorf("quality plan %d is still running", plan.ID)
			}
			if qualitySignalCovered(current, observedAt) {
				continue
			}
			return fmt.Errorf("quality plan %d could not be claimed", plan.ID)
		}
	}
	return nil
}

// Called immediately after real transport responses, before protocol retry or
// status mapping. Stream failures also report their classified status separately.
func (s *RateLimitService) observeQualityResponse(ctx context.Context, account *Account, response *http.Response, err error) {
	if s == nil || err != nil || response == nil {
		return
	}
	ctx = availabilityFaultResponseContext(ctx, response)
	s.observeQualityStatus(ctx, account, response.StatusCode)
	if response.StatusCode >= 200 && response.StatusCode < 300 && s.qualityTrigger != nil && s.qualityTrigger.availability != nil && account != nil && ctx.Value(qualityProbeContextKey{}) == nil {
		observed, _ := ctx.Value(availabilityReadFaultKey{}).(*availabilityReadFault)
		if observed != nil {
			if source, _ := ctx.Value(availabilityFaultSourceKey{}).(*availabilityFaultSource); source != nil && source.confirmed {
				observed.source.Store(source)
			}
		}
		if response.Body != nil && response.Body != http.NoBody {
			response.Body = &availabilityFaultBody{ReadCloser: response.Body, ctx: ctx, trigger: s.qualityTrigger, account: *availabilityFaultIdentity(account), observed: observed}
		}
	}
}

// A successful response header does not attest to its body. Only a real read
// failure invalidates evidence; normal EOF, caller cancellation and explicit
// cleanup must not turn a completed request into an upstream fault.
type availabilityFaultBody struct {
	io.ReadCloser
	ctx      context.Context
	trigger  *quality5xxTrigger
	account  Account
	observed *availabilityReadFault
	closing  atomic.Bool
	once     sync.Once
}

func (b *availabilityFaultBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrUpstreamKeyCapacity) && !errors.Is(err, ErrUpstreamKeyPolicy) && !IsOpenAITurnAdmissionError(err) && b.ctx.Err() == nil && !b.closing.Load() {
		b.once.Do(func() {
			if b.observed != nil {
				b.observed.observed.Store(true)
			}
			b.trigger.invalidateAvailability(b.ctx, &b.account, 0)
		})
	}
	return n, err
}

func (b *availabilityFaultBody) Close() error {
	b.closing.Store(true)
	return b.ReadCloser.Close()
}

// Both transport status and semantic failure status feed the same coalescing
// queue. Probe context is preserved to prevent recursive tests.
func (s *RateLimitService) observeQualityStatus(ctx context.Context, account *Account, status int) {
	if s != nil {
		s.qualityTrigger.Observe(ctx, account, status)
	}
}

// The protocol parser, not raw EOF, decides whether a response is incomplete.
// This is independent of 5xx quality protection and never fabricates a status.
func (s *RateLimitService) observeAvailabilityIncomplete(ctx context.Context, account *Account, clientDisconnected bool) {
	if s == nil || clientDisconnected || ctx.Err() != nil {
		return
	}
	s.qualityTrigger.invalidateAvailability(ctx, account, 0)
}

// GetConn alone can mean waiting in the local HTTP connection pool. Only
// network work or an obtained connection supports a transport fault verdict.
// Compose with existing timing/BPS traces without replacing their context data.
func availabilityTransportContext(ctx context.Context) (context.Context, *atomic.Bool) {
	started := &atomic.Bool{}
	mark := func() { started.Store(true) }
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart:             func(httptrace.DNSStartInfo) { mark() },
		ConnectStart:         func(string, string) { mark() },
		TLSHandshakeStart:    mark,
		GotConn:              func(httptrace.GotConnInfo) { mark() },
		WroteHeaders:         mark,
		WroteRequest:         func(httptrace.WroteRequestInfo) { mark() },
		GotFirstResponseByte: mark,
	}), started
}

func (s *RateLimitService) observeAvailabilityTransportFailure(ctx context.Context, account *Account, err error, networkStarted bool) {
	if s == nil || err == nil || !networkStarted || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrUpstreamKeyCapacity) || errors.Is(err, ErrUpstreamKeyPolicy) || IsOpenAITurnAdmissionError(err) {
		return
	}
	var handshakeErr *openAIWSHandshakeError
	if errors.As(err, &handshakeErr) && !handshakeErr.transportFailed {
		return
	}
	s.qualityTrigger.invalidateAvailability(ctx, account, 0)
}

func (s *RateLimitService) beginAvailabilityTransport(req *http.Request, account *Account) (*http.Request, func(*http.Response, error)) {
	if s == nil || s.qualityTrigger == nil || s.qualityTrigger.availability == nil || account == nil || req.Context().Value(qualityProbeContextKey{}) != nil {
		return req, func(*http.Response, error) {}
	}
	// A previous send's proof is never inherited by a retry or another grant.
	ctx, started := availabilityTransportContext(availabilityFaultWithoutSource(req.Context()))
	if account.AuthConnectionID != "" && account.AuthConnectionParentRoute != nil {
		scope := availabilityScopeForAccount(&AvailabilityRequestScope{}, req, account)
		if digest, valid := availabilityFaultRequestDigest(req); valid && scope != nil && scope.ConnectionScope != "" {
			ctx = context.WithValue(ctx, availabilityFaultSourceKey{}, &availabilityFaultSource{accountID: account.ID, parentRoute: *account.AuthConnectionParentRoute, scope: scope.ConnectionScope, digest: digest})
		}
	}
	var once sync.Once
	identity := availabilityFaultIdentity(account)
	return req.WithContext(ctx), func(response *http.Response, err error) {
		// A response+error can be a local redirect rejection. Status/body
		// observations retain their existing, separate classification.
		if response == nil && err != nil {
			// Without a returned request, an adapter rewrite cannot be ruled out.
			once.Do(func() {
				s.observeAvailabilityTransportFailure(availabilityFaultWithoutSource(ctx), identity, err, started.Load())
			})
		}
	}
}

// Select an execution-only test for the account's actual model route. Never
// bypass BPS to test direct ticket state when diagnosing the BPS route itself.
func quality5xxTestConfig(account *Account, model string, cfg PelicanTestConfig) (PelicanTestConfig, bool) {
	if cfg.Availability != nil {
		// A ticket state probe and a substituted question cannot confirm the
		// configured answer route. Preserve samples, prompt and reasoning.
		return cfg, cfg.Quality != nil && cfg.Quality.TriggerOnUpstream5xx && !cfg.BPSRecoveryPending
	}
	cfg.ParallelCount = 1
	if cfg.QuestionKind == QualityRandomQuestionKind || cfg.QuestionKind == QualityCialloQuestionKind {
		// Preserve the configured external judge. Never substitute the public
		// fixed candy answer or bypass judging for a random reasoning rule.
		return cfg, !cfg.BPSRecoveryPending
	}
	if len(cfg.ModelIDs) <= 1 && openAICodexStateProbeUnsupportedReason(account, model, false) == "" {
		cfg.QuestionKind = OpenAICodexStateProbeQuestionKind
		return cfg, true
	}
	cfg.QuestionKind = "candy"
	cfg.Prompt = CandyPrompt
	applyOutcome := true
	if cfg.Quality != nil {
		policy := *cfg.Quality
		policy.ExpectedAnswer = "21"
		policy.Judge = nil
		cfg.Quality = &policy
		// Only a direct state probe may advance an owned BPS recovery rule.
		// A correct BPS candy answer cannot prove direct routing has recovered.
		applyOutcome = policy.Action != QualityActionEnableBPS && !cfg.BPSRecoveryPending
	}
	return cfg, applyOutcome
}

func qualitySignalCovered(plan *ScheduledTestPlan, observedAt time.Time) bool {
	if plan.PelicanConfig != nil && plan.PelicanConfig.Availability != nil {
		return false // An old round's finish time does not prove its fault version.
	}
	if plan.PelicanConfig != nil && plan.PelicanConfig.Quality != nil && plan.PelicanConfig.Quality.Action == QualityActionRemoveModel {
		return false
	}
	return plan.LastRunAt != nil && !plan.LastRunAt.Before(observedAt)
}
