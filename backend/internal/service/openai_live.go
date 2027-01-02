package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	coderws "github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const (
	defaultLiveMaxSessionDuration = time.Hour
	liveLeaseRefreshInterval      = 20 * time.Second
	liveRedisOperationTimeout     = 3 * time.Second
	liveClosedRecordTTL           = 24 * time.Hour
	liveObserverPollInterval      = 250 * time.Millisecond
	liveObserverStoreRetryLimit   = 5
	liveUpstreamBodyLimit         = 2 << 20
)

// liveObserverStoreRetryInterval 是 var 以便测试缩短 store 报错的重试等待。
var liveObserverStoreRetryInterval = time.Second

var (
	chatGPTLiveCallsURL         = "https://chatgpt.com/backend-api/codex/realtime/calls?intent=quicksilver&architecture=avas"
	chatGPTLiveSidebandBaseURL  = "wss://chatgpt.com/backend-api/codex"
	errLiveUpstreamSessionEnded = fmt.Errorf("%w: upstream confirmed session end", ErrLiveCallNotFound)
)

type liveFrameConn interface {
	ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error)
	WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error
	Close() error
}

func liveSidebandReadError(err error) error {
	if coderws.CloseStatus(err) == coderws.StatusNormalClosure {
		return ErrLiveCallNotFound
	}
	return err
}

func hashLiveCallID(callID string) string {
	sum := sha256.Sum256([]byte(callID))
	return hex.EncodeToString(sum[:])
}

func liveGroupID(groupID *int64) int64 {
	if groupID == nil {
		return 0
	}
	return *groupID
}

func liveOptionalID(value int64) *int64 {
	if value <= 0 {
		return nil
	}
	result := value
	return &result
}

func (s *OpenAIGatewayService) liveStore() (LiveCallStore, error) {
	if s == nil || s.cache == nil {
		return nil, ErrLiveUnavailable
	}
	store, ok := s.cache.(LiveCallStore)
	if !ok {
		return nil, ErrLiveUnavailable
	}
	return store, nil
}

func (s *OpenAIGatewayService) liveConcurrencyCache() (LiveConcurrencyCache, error) {
	if s == nil || s.concurrencyService == nil || s.concurrencyService.cache == nil {
		return nil, ErrLiveUnavailable
	}
	cache, ok := s.concurrencyService.cache.(LiveConcurrencyCache)
	if !ok {
		return nil, ErrLiveUnavailable
	}
	return cache, nil
}

func (s *OpenAIGatewayService) liveMaxSessionDuration() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.Live.MaxSessionDurationSeconds > 0 {
		return time.Duration(s.cfg.Gateway.Live.MaxSessionDurationSeconds) * time.Second
	}
	return defaultLiveMaxSessionDuration
}

func ValidateLiveCallRequest(request *LiveCallRequest) error {
	if request == nil || strings.TrimSpace(request.SDP) == "" {
		return errors.New("sdp is required")
	}
	if len(request.Session) == 0 || !json.Valid(request.Session) {
		return errors.New("session must be valid JSON")
	}
	var sessionObject map[string]json.RawMessage
	if err := json.Unmarshal(request.Session, &sessionObject); err != nil {
		return errors.New("session must be a JSON object")
	}
	if sessionObject == nil {
		return errors.New("session must be a JSON object")
	}
	return nil
}

// CreateLiveCall 创建 Frameless 会话。调用方须在调用期间持有普通用户槽位；
// 调度器持有的普通账号槽位会被同一个 Live 租约原子接替。
func (s *OpenAIGatewayService) CreateLiveCall(
	ctx context.Context,
	request *LiveCallRequest,
	identity LiveCallIdentity,
	userMaxConcurrency int,
) (*LiveCallCreated, error) {
	if err := ValidateLiveCallRequest(request); err != nil {
		return nil, err
	}
	store, err := s.liveStore()
	if err != nil {
		return nil, err
	}
	liveCache, err := s.liveConcurrencyCache()
	if err != nil {
		return nil, err
	}
	attestation, attestationCiphertext, err := s.prepareLiveAttestation(ctx)
	if err != nil {
		return nil, err
	}

	excluded := make(map[int64]struct{})
	// Live 仅记录时长和零金额用量，不按文本 token 计价。
	ctx = WithOpenAIProfitControlSuppressed(ctx)
	if snapshot := s.schedulerSnapshot; snapshot != nil && snapshot.localSnapshotReader != nil {
		check := liveAccountRecheck(func(ctx context.Context, id int64, selectedMax int) error {
			groupID := identity.GroupID
			if primary, restricted := primaryOnlyGroupFromContext(ctx); restricted {
				if groupID != nil && *groupID != primary {
					return ErrLiveAccountIneligible
				}
				groupID = &primary
			}
			// Read membership and capabilities from the same local view, not
			// account details that might still exist in another group's bucket.
			current, _, err := snapshot.ListSchedulableAccounts(ctx, groupID, PlatformOpenAI, false)
			if err != nil {
				return err
			}
			for i := range current {
				a := &current[i]
				if a.ID == id && a.IsSchedulable() && s.openAIAccountMatchesRequestGroup(ctx, a, groupID) &&
					a.supportsOpenAIEndpointCapabilityForRequest(ctx, OpenAIEndpointCapabilityLive) &&
					(selectedMax > 0 || a.Concurrency <= 0) {
					return nil
				}
			}
			return ErrLiveAccountIneligible
		})
		ctx = context.WithValue(ctx, liveAccountRecheckKey{}, check)
	}
	var lastErr error
	// joint tracks the Key/user Live members that survive across SDP retry
	// attempts. Retain the last account identity even after account-only
	// release: a delayed migration must not take over a later retry.
	type liveJointLease struct {
		leaseID   string
		accountID int64
	}
	var joint liveJointLease
	releaseJoint := func() {
		if joint.leaseID == "" {
			return
		}
		s.releaseLiveLease(joint.accountID, identity.UserID, identity.APIKeyID, joint.leaseID)
		joint = liveJointLease{}
	}

	// A binding change before ownership transfer is not an SDP attempt.
	// Bound stale snapshot scans separately even under continual churn.
	const maxStaleSelections = 64
	for attempts := 0; attempts < 4 && len(excluded) < maxStaleSelections; {
		selection, _, selectErr := s.SelectAccountWithSchedulerForCapability(
			ctx,
			identity.GroupID,
			"",
			uuid.NewString(),
			"",
			excluded,
			OpenAIUpstreamTransportHTTPSSE,
			OpenAIEndpointCapabilityLive,
			false,
			false,
			false,
		)
		if selectErr != nil {
			releaseJoint()
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, selectErr
		}
		if selection == nil || selection.Account == nil || !selection.Acquired {
			if selection != nil && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			releaseJoint()
			return nil, ErrLiveConcurrencyFull
		}

		account := selection.Account
		if identity.BeforeGeneration != nil {
			if err := identity.BeforeGeneration(ctx, account); err != nil {
				selection.ReleaseFunc()
				releaseJoint()
				return nil, err
			}
		}
		// Moderation can outlive the signed snapshot used by selection.
		// Recheck both initial and migration targets before opening the handoff.
		if snapshot := s.schedulerSnapshot; snapshot != nil && snapshot.localSnapshotReader != nil {
			current, err := snapshot.GetAccount(ctx, account.ID)
			if err != nil {
				selection.ReleaseFunc()
				releaseJoint()
				return nil, err
			}
			if current == nil || !current.IsSchedulable() || !current.supportsOpenAIEndpointCapabilityForRequest(ctx, OpenAIEndpointCapabilityLive) ||
				(account.Concurrency <= 0 && current.Concurrency > 0) {
				selection.ReleaseFunc()
				excluded[account.ID] = struct{}{}
				continue
			}
		}
		if joint.leaseID == "" {
			leaseID := generateRequestID()
			acquireCtx, cancelAcquire := context.WithTimeout(ctx, liveRedisOperationTimeout)
			acquired, acquireErr := acquireLiveLeaseForIdentity(
				acquireCtx,
				liveCache,
				identity,
				account.ID,
				account.Concurrency,
				selection.AccountRequestID,
				identity.UserID,
				userMaxConcurrency,
				identity.UserRequestID,
				identity.APIKeyID,
				identity.APIKeyConcurrencyLimit,
				leaseID,
			)
			cancelAcquire()
			if acquireErr != nil || !acquired {
				selection.ReleaseFunc()
				if errors.Is(acquireErr, ErrLiveAccountIneligible) {
					// No member moved. Keep the exact ordinary Key/user reservations.
					excluded[account.ID] = struct{}{}
					continue
				}
				if acquireErr != nil {
					s.releaseLiveLease(account.ID, identity.UserID, identity.APIKeyID, leaseID)
					if identity.KeyReservation != nil {
						identity.KeyReservation.Release()
						identity.KeyReservation = nil
					}
					if errors.Is(acquireErr, ErrAPIKeyConcurrencyLimit) {
						return nil, acquireErr
					}
					return nil, fmt.Errorf("%w: acquire Live lease: %w", ErrLiveUnavailable, acquireErr)
				}
				return nil, ErrLiveConcurrencyFull
			}
			joint = liveJointLease{leaseID: leaseID, accountID: account.ID}
		} else {
			// Retried SDP: keep the joint Key/user members and migrate only the
			// account member to the newly selected account. The new ordinary
			// account reservation is consumed atomically, never double counted.
			migrateCtx, cancelMigrate := context.WithTimeout(ctx, liveRedisOperationTimeout)
			migrated, migrateErr := migrateLiveLeaseAccount(
				migrateCtx,
				liveCache,
				identity,
				account,
				selection.AccountRequestID,
				joint.leaseID,
				joint.accountID,
			)
			cancelMigrate()
			if migrateErr != nil || !migrated {
				selection.ReleaseFunc()
				if migrateErr != nil {
					if errors.Is(migrateErr, ErrLiveAccountIneligible) {
						excluded[account.ID] = struct{}{}
						continue
					}
					if errors.Is(migrateErr, ErrLiveConcurrencyFull) {
						excluded[account.ID] = struct{}{}
						attempts++ // preserve the existing capacity retry bound
						lastErr = migrateErr
						continue
					}
					releaseJoint()
					return nil, fmt.Errorf("%w: migrate Live account: %w", ErrLiveUnavailable, migrateErr)
				}
				releaseJoint()
				return nil, ErrLiveConcurrencyFull
			}
			joint.accountID = account.ID
		}
		attempts++
		leaseID := joint.leaseID

		// SDP establishment already owns the Live member. Renew it before the
		// observer/sideband controller exists, and stop the POST on lease loss.
		pendingCtx, cancelPending := context.WithCancelCause(ctx)
		pendingDone := make(chan struct{})
		go func() {
			defer close(pendingDone)
			ticker := time.NewTicker(liveLeaseRefreshInterval)
			defer ticker.Stop()
			for {
				select {
				case <-pendingCtx.Done():
					return
				case <-ticker.C:
					if !s.refreshLiveLease(&LiveCallRecord{AccountID: account.ID, UserID: identity.UserID, APIKeyID: identity.APIKeyID, LeaseID: leaseID}) {
						cancelPending(ErrAPIKeySlotLeaseLost)
						return
					}
				}
			}
		}()
		owner := &LiveCallRecord{AccountID: account.ID, UserID: identity.UserID, APIKeyID: identity.APIKeyID, LeaseID: leaseID, MediaAuthority: s.liveMediaAuthority()}
		created, createErr := s.createUpstreamLiveCall(pendingCtx, account, request, attestation, owner)
		if errors.Is(context.Cause(pendingCtx), ErrAPIKeySlotLeaseLost) {
			createErr = errors.Join(createErr, ErrAPIKeySlotLeaseLost)
		}
		cancelPending(context.Canceled)
		<-pendingDone
		selection.ReleaseFunc()
		if createErr != nil {
			if created != nil || errors.Is(createErr, ErrLiveUpstreamUncertain) {
				if !s.finishRegionalLiveMedia(owner, false) {
					releaseJoint()
				}
				return nil, createErr
			}
			// Release only the failed account member; the joint Key/user members
			// stay owned by this creation until the SDP retries are exhausted.
			if media, regional := liveCache.(LiveMediaFinalizer); regional && owner.UpstreamKeyLease != nil {
				cleanup, stop := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
				rejectErr := media.RejectLiveMediaKey(cleanup, owner)
				stop()
				if rejectErr != nil {
					// A refusal proves there is no media. Fail closed on a lost
					// detach acknowledgement; the worker finishes the whole lease.
					s.finishRegionalLiveMedia(owner, true)
					releaseJoint()
					return nil, errors.Join(createErr, rejectErr)
				}
			} else {
				s.releaseLiveLeaseAccount(account.ID, leaseID)
			}
			if !s.shouldFailoverLiveCreateError(account, createErr) {
				releaseJoint()
				return nil, createErr
			}
			excluded[account.ID] = struct{}{}
			lastErr = createErr
			continue
		}

		now := time.Now()
		model := strings.TrimSpace(gjson.GetBytes(request.Session, "model").String())
		if model == "" {
			model = "gpt-live"
		}
		record := &LiveCallRecord{
			CallID:                created.CallID,
			CallHash:              hashLiveCallID(created.CallID),
			AccountID:             account.ID,
			APIKeyID:              identity.APIKeyID,
			UserID:                identity.UserID,
			GroupID:               liveGroupID(identity.GroupID),
			SubscriptionID:        liveGroupID(identity.SubscriptionID),
			LeaseID:               leaseID,
			MediaAuthority:        owner.MediaAuthority,
			Model:                 model,
			CreatedAt:             now,
			ExpiresAt:             now.Add(s.liveMaxSessionDuration()),
			Controller:            LiveControllerPending,
			UserAgent:             identity.UserAgent,
			IPAddress:             identity.IPAddress,
			InboundEndpoint:       identity.InboundEndpoint,
			AttestationCiphertext: attestationCiphertext,
			UpstreamKeyLease:      created.UpstreamKeyLease,
		}
		mappingTTL := s.liveMaxSessionDuration() + 5*time.Minute
		if saveErr := store.SaveLiveCall(ctx, record, mappingTTL); saveErr != nil {
			if !s.finishRegionalLiveMedia(record, false) {
				releaseJoint()
			}
			return nil, fmt.Errorf("save live call mapping: %w", saveErr)
		}
		created.Account = account
		go s.observeLiveCall(record)
		return created, nil
	}
	// Retryable failures released only each attempt's account member; the joint
	// Key/user members are owned until the creation reaches a terminal state.
	// Exhausting the attempts must release them now instead of waiting for TTL.
	releaseJoint()
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrLiveUnavailable
}

// Redis handoff runs under the account row lock. Regional SQL checks the
// binding in its own transfer transaction, not in a second transaction here.
func withLiveAccount(ctx context.Context, cache LiveConcurrencyCache, id int64, selectedMax int, move func() (bool, error)) (bool, error) {
	if guard, ok := cache.(interface {
		WithLiveAccount(context.Context, int64, int, func() (bool, error)) (bool, error)
	}); ok {
		return guard.WithLiveAccount(ctx, id, selectedMax, move)
	}
	return move()
}

// acquireLiveLeaseForIdentity atomically moves the exact ordinary account,
// user and key members into one joint Live lease, so no dimension is counted
// twice. A cache without transfer support falls back to the legacy allowance
// acquire; the production cache always supports the exact transfer. A retried
// SDP attempt never re-enters here: the joint Key/user members are retained and
// only the account member is migrated.
func acquireLiveLeaseForIdentity(
	ctx context.Context,
	liveCache LiveConcurrencyCache,
	identity LiveCallIdentity,
	accountID int64,
	accountMax int,
	accountRequestID string,
	userID int64,
	userMax int,
	userRequestID string,
	apiKeyID int64,
	apiKeyMax int,
	leaseID string,
) (bool, error) {
	transfer, transferOK := liveCache.(LiveLeaseTransferCache)
	keyReservation := identity.KeyReservation
	if transferOK {
		keyRequestID := ""
		if keyReservation != nil {
			keyRequestID = keyReservation.RequestID()
		}
		if apiKeyMax > 0 && keyRequestID == "" {
			// A limited key must own its exact waited member. A consumed or
			// missing reservation must fail closed: the handoff cannot invent
			// capacity or lean on the legacy allowance. A retried SDP keeps its
			// joint lease and never needs this path again.
			if keyReservation != nil {
				keyReservation.Consume()
			}
			return false, ErrAPIKeyReservationLost
		}
		request := LiveLeaseTransferRequest{
			AccountID:        accountID,
			AccountMax:       accountMax,
			AccountRequestID: accountRequestID,
			UserID:           userID,
			UserMax:          userMax,
			UserRequestID:    userRequestID,
			APIKeyID:         apiKeyID,
			APIKeyMax:        apiKeyMax,
			KeyRequestID:     keyRequestID,
			LeaseID:          leaseID,
		}
		var beforeMove func()
		if keyRequestID != "" {
			beforeMove = keyReservation.PauseRenewal
		}
		acquired, err := withLiveAccount(ctx, liveCache, accountID, request.AccountMax, func() (bool, error) {
			return transfer.AcquireLiveLeaseTransferring(ctx, request, beforeMove)
		})
		if err == nil && acquired {
			if keyRequestID != "" {
				keyReservation.Consume()
			}
			return true, nil
		}
		if errors.Is(err, ErrLiveLeaseTransferUncertain) {
			// The transfer may or may not have reached Redis. Do not start SDP;
			// fence and remove exactly this transfer's members under a bounded,
			// detached context, then mark the key reservation as belonging to
			// the (aborted) successor so the original release cannot delete the
			// successor state.
			cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), liveRedisOperationTimeout)
			abortErr := transfer.AbortLiveLeaseTransfer(cleanupCtx, request)
			cancelCleanup()
			if keyRequestID != "" {
				keyReservation.Consume()
			}
			if abortErr != nil {
				return false, fmt.Errorf("%w: abort Live transfer: %v", ErrLiveUnavailable, abortErr)
			}
			return false, fmt.Errorf("%w: %v", ErrLiveUnavailable, err)
		}
		// Definite refusal: the ordinary sources still exist and stay owned by
		// the caller's release paths.
		return false, err
	}
	if keyReservation != nil {
		keyReservation.Release()
	}
	return liveCache.AcquireLiveLease(ctx, accountID, accountMax, userID, userMax, apiKeyID, apiKeyMax, leaseID, true)
}

// migrateLiveLeaseAccount keeps the joint Key/user members of an existing Live
// lease and atomically replaces its account member with the new selection. The
// Key is never released or re-queued, and the new ordinary account member is
// consumed by the same Redis operation.
func migrateLiveLeaseAccount(
	ctx context.Context,
	liveCache LiveConcurrencyCache,
	identity LiveCallIdentity,
	account *Account,
	accountRequestID string,
	leaseID string,
	replacedAccountID int64,
) (bool, error) {
	transfer, ok := liveCache.(LiveLeaseTransferCache)
	if !ok || account == nil {
		return false, ErrLiveUnavailable
	}
	request := LiveLeaseTransferRequest{
		AccountID:         account.ID,
		AccountMax:        account.Concurrency,
		AccountRequestID:  accountRequestID,
		UserID:            identity.UserID,
		APIKeyID:          identity.APIKeyID,
		LeaseID:           leaseID,
		ReplacedAccountID: replacedAccountID,
	}
	acquired, err := withLiveAccount(ctx, liveCache, account.ID, request.AccountMax, func() (bool, error) {
		return transfer.MigrateLiveLeaseAccount(ctx, request)
	})
	if err != nil {
		if errors.Is(err, ErrLiveLeaseTransferUncertain) {
			cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), liveRedisOperationTimeout)
			abortErr := transfer.AbortLiveLeaseTransfer(cleanupCtx, request)
			cancelCleanup()
			if abortErr != nil {
				return false, fmt.Errorf("%w: abort Live migration: %v", ErrLiveUnavailable, abortErr)
			}
			return false, fmt.Errorf("%w: %v", ErrLiveUnavailable, err)
		}
		return false, err
	}
	return acquired, nil
}

// releaseLiveLeaseAccount frees only the failed account's Live member; the
// joint Key/user members survive for the next SDP retry attempt.
func (s *OpenAIGatewayService) releaseLiveLeaseAccount(accountID int64, leaseID string) {
	cache, err := s.liveConcurrencyCache()
	if err != nil {
		return
	}
	release, ok := cache.(LiveLeaseTransferCache)
	if !ok || accountID <= 0 || leaseID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	defer cancel()
	if err := release.ReleaseLiveLeaseAccount(ctx, accountID, leaseID); err != nil {
		logger.L().Warn("openai_live_release_account_lease_failed",
			zap.Int64("account_id", accountID),
			zap.Error(err),
		)
	}
}

func (s *OpenAIGatewayService) shouldFailoverLiveCreateError(account *Account, err error) bool {
	if errors.Is(err, ErrLiveUpstreamUncertain) || errors.Is(err, ErrAPIKeySlotLeaseLost) {
		return false
	}
	var upstreamErr *UpstreamFailoverError
	if !errors.As(err, &upstreamErr) {
		// 凭证读取和网络传输错误都可能只影响当前账号或代理。
		return true
	}
	return s.shouldFailoverOpenAIUpstreamResponse(account,
		upstreamErr.StatusCode,
		"",
		upstreamErr.ResponseBody,
	)
}

func (s *OpenAIGatewayService) createUpstreamLiveCall(
	ctx context.Context,
	account *Account,
	request *LiveCallRequest,
	attestation string,
	owner *LiveCallRecord,
) (*LiveCallCreated, error) {
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		logLiveCreateStageFailure(ctx, account.ID, "access_token", err)
		return nil, err
	}
	body, err := json.Marshal(struct {
		SDP     string          `json:"sdp"`
		Session json.RawMessage `json:"session"`
	}{
		SDP:     request.SDP,
		Session: request.Session,
	})
	if err != nil {
		return nil, err
	}
	reqCtx := WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI))
	upstreamReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, chatGPTLiveCallsURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		logLiveCreateStageFailure(ctx, account.ID, "authentication_headers", err)
		return nil, err
	}
	for key, values := range authHeaders {
		for _, value := range values {
			upstreamReq.Header.Add(key, value)
		}
	}
	upstreamReq.Host = "chatgpt.com"
	if err := resolveAndSetOpenAIChatGPTAccountHeaders(ctx, s.accountRepo, upstreamReq.Header, account); err != nil {
		logLiveCreateStageFailure(ctx, account.ID, "account_headers", err)
		return nil, err
	}
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Accept", "application/sdp")
	upstreamReq.Header.Set(liveAttestationHeader, attestation)
	applyLiveUpstreamIdentityHeaders(upstreamReq.Header)
	upstreamReq = bindOpenAIAgentPublicKey(upstreamReq, s.accountRepo, account)
	cache, _ := s.liveConcurrencyCache()
	media, regional := cache.(LiveMediaFinalizer)
	var keyLease *PersistentUpstreamKeyLease
	keyAuthority, hasAuthority := s.httpUpstream.(PersistentUpstreamKeyConcurrency)
	if hasAuthority {
		acquireCtx := ctx
		if regional {
			if owner == nil || owner.MediaAuthority != media.LiveMediaAuthority() {
				return nil, ErrLiveIdentityMismatch
			}
			acquireCtx = WithLiveMediaKeyOwner(ctx, owner)
		}
		keyLease, err = keyAuthority.AcquirePersistentUpstreamKeySlots(acquireCtx, upstreamReq)
		if regional {
			owner.UpstreamKeyLease = keyLease
		}
		if err != nil {
			return nil, err
		}
		if keyLease != nil {
			upstreamReq = upstreamReq.WithContext(WithPersistentUpstreamKeyLease(upstreamReq.Context(), keyLease))
		}
	} else if upstreamKeyAdmissionRequired(s.cfg) {
		return nil, ErrUpstreamKeyPolicy
	}
	releaseRedisKey := func() {
		if !regional && keyLease != nil {
			_ = keyAuthority.ReleasePersistentUpstreamKeySlots(context.WithoutCancel(ctx), keyLease)
		}
	}
	uncertain := func(cause error) error {
		if keyLease == nil && !regional {
			return cause
		}
		// The POST may have created a WebRTC session even without a readable
		// reply. Keep its durable member, and never replay this creation.
		return errors.Join(ErrLiveUnavailable, ErrLiveUpstreamUncertain, cause)
	}
	if ctx.Err() != nil {
		releaseRedisKey()
		return nil, context.Cause(ctx)
	}

	resp, err := s.doOpenAIUpstream(upstreamReq, resolveAccountProxyURL(account), account)
	if err != nil {
		logLiveCreateStageFailure(ctx, account.ID, "upstream_transport", err)
		if IsUpstreamKeyAdmissionFailure(err) || IsOpenAITurnAdmissionError(err) || IsOpenAIRPMError(err) || errors.Is(err, errOpenAIRequestProxyUnavailable) {
			releaseRedisKey()
			return nil, err
		}
		return nil, uncertain(err)
	}
	defer func() { _ = resp.Body.Close() }()
	// A definite refusal remains one even when its error body is truncated.
	// Conversely, a readable gateway error cannot prove the POST was rejected.
	rejected := resp.StatusCode >= 400 && resp.StatusCode < 500 && (!regional || resp.StatusCode != http.StatusRequestTimeout)
	if rejected {
		releaseRedisKey()
	}
	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, liveUpstreamBodyLimit+1))
	if len(responseBody) > liveUpstreamBodyLimit {
		readErr = errors.New("live upstream response is too large")
	}
	if readErr != nil {
		if !rejected {
			return nil, uncertain(readErr)
		}
		if !regional {
			// Redis historically retries a failed body read after returning the Key.
			return nil, readErr
		}
		responseBody = nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logLiveUpstreamFailure(ctx, account.ID, resp.StatusCode, resp.Header, responseBody)
		refusal := &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: responseBody, ResponseHeaders: resp.Header.Clone()}
		// Keep existing unmetered retries for an explicit invalid-request
		// refusal wrapped as service unavailable, not arbitrary 5xx bodies.
		invalidRequest := keyLease == nil && resp.StatusCode == http.StatusServiceUnavailable &&
			gjson.ValidBytes(responseBody) && gjson.GetBytes(responseBody, "error.type").String() == "invalid_request_error"
		if rejected || invalidRequest {
			return nil, refusal
		}
		return nil, uncertain(refusal)
	}
	callID, err := liveCallIDFromLocation(resp.Header.Get("Location"))
	if err != nil {
		return nil, uncertain(err)
	}
	return &LiveCallCreated{
		SDP:              responseBody,
		CallID:           callID,
		Location:         resp.Header.Get("Location"),
		UpstreamKeyLease: keyLease,
	}, nil
}

func logLiveCreateStageFailure(ctx context.Context, accountID int64, stage string, err error) {
	logger.FromContext(ctx).Warn(
		"OpenAI Live 创建阶段失败",
		zap.Int64("account_id", accountID),
		zap.String("stage", stage),
		zap.String("error_type", fmt.Sprintf("%T", err)),
	)
}

func logLiveUpstreamFailure(
	ctx context.Context,
	accountID int64,
	statusCode int,
	headers http.Header,
	body []byte,
) {
	errorType := strings.TrimSpace(gjson.GetBytes(body, "error.type").String())
	errorCode := strings.TrimSpace(gjson.GetBytes(body, "error.code").String())
	errorMessage := strings.TrimSpace(gjson.GetBytes(body, "error.message").String())
	if errorType == "" {
		errorType = strings.TrimSpace(gjson.GetBytes(body, "type").String())
	}
	if errorCode == "" {
		errorCode = strings.TrimSpace(gjson.GetBytes(body, "code").String())
	}
	if errorMessage == "" {
		errorMessage = strings.TrimSpace(gjson.GetBytes(body, "message").String())
	}
	if errorMessage == "" {
		errorMessage = strings.TrimSpace(gjson.GetBytes(body, "detail").String())
	}

	logger.FromContext(ctx).Warn(
		"OpenAI Live 上游拒绝请求",
		zap.Int64("account_id", accountID),
		zap.Int("upstream_status_code", statusCode),
		zap.String("upstream_error_type", truncateOpenAIWSLogValue(errorType, 120)),
		zap.String("upstream_error_code", truncateOpenAIWSLogValue(errorCode, 120)),
		zap.String("upstream_error_message", truncateOpenAIWSLogValue(errorMessage, 300)),
		zap.String("upstream_content_type", truncateOpenAIWSLogValue(headers.Get("Content-Type"), 120)),
		zap.String("upstream_server", truncateOpenAIWSLogValue(headers.Get("Server"), 120)),
		zap.String("upstream_cf_mitigated", truncateOpenAIWSLogValue(headers.Get("Cf-Mitigated"), 120)),
		zap.String("upstream_cf_ray", truncateOpenAIWSLogValue(headers.Get("Cf-Ray"), 120)),
		zap.String("upstream_request_id", truncateOpenAIWSLogValue(headers.Get("X-Request-Id"), 120)),
	)
}

func liveCallIDFromLocation(location string) (string, error) {
	location = strings.TrimSpace(location)
	if location == "" {
		return "", errors.New("live upstream response has no Location")
	}
	parsed, err := url.Parse(location)
	if err != nil {
		return "", fmt.Errorf("parse live Location: %w", err)
	}
	callID := strings.TrimSpace(path.Base(strings.TrimSuffix(parsed.Path, "/")))
	if callID == "" || callID == "." || callID == "codex" {
		return "", errors.New("live upstream Location has no call id")
	}
	return callID, nil
}

func applyLiveUpstreamIdentityHeaders(headers http.Header) {
	headers.Set("OpenAI-Alpha", "quicksilver=v2")
	ensureCodexIdentityHeaders(headers)
	enforceCodexIdentityHeaders(headers)
	if strings.TrimSpace(headers.Get("session-id")) == "" {
		headers.Set("session-id", uuid.NewString())
	}
	if strings.TrimSpace(headers.Get("thread-id")) == "" {
		headers.Set("thread-id", uuid.NewString())
	}
	// Realtime/Live 不使用 Responses 的实验头。
	headers.Del("OpenAI-Beta")
}

func (s *OpenAIGatewayService) liveSidebandHeaders(
	ctx context.Context,
	account *Account,
	record *LiveCallRecord,
) (http.Header, error) {
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	headers, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, err
	}
	if err := resolveAndSetOpenAIChatGPTAccountHeaders(ctx, s.accountRepo, headers, account); err != nil {
		return nil, err
	}
	attestation, err := s.decryptLiveAttestation(record)
	if err != nil {
		return nil, err
	}
	headers.Set(liveAttestationHeader, attestation)
	applyLiveUpstreamIdentityHeaders(headers)
	return headers, nil
}

func (s *OpenAIGatewayService) dialLiveSideband(ctx context.Context, record *LiveCallRecord) (liveFrameConn, error) {
	account, err := s.accountRepo.GetByID(ctx, record.AccountID)
	if err != nil {
		return nil, err
	}
	if account == nil || !accountAllowedByAPIKeyGroup(ctx, account) || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityLive) {
		return nil, ErrLiveUnavailable
	}
	proxyURL := resolveAccountProxyURL(account)
	if account.OpenAIRequestProxyEnabled() {
		route, ok := openAIRequestProxyFromContext(ctx, account.ID)
		if !ok {
			return nil, errOpenAIRequestProxyUnavailable
		}
		proxyURL = route.proxy
	}
	if _, err := ValidateOpenAIRequestProxyEgress(ctx, account.ID, proxyURL); err != nil {
		return nil, err
	}
	headers, err := s.liveSidebandHeaders(ctx, account, record)
	if err != nil {
		return nil, err
	}
	target := strings.TrimRight(chatGPTLiveSidebandBaseURL, "/") + "/" + url.PathEscape(record.CallID)
	conn, status, _, err := s.getOpenAIWSPassthroughDialer().Dial(ctx, target, headers, proxyURL)
	if err != nil {
		return nil, fmt.Errorf("dial live sideband (status %d): %w", status, err)
	}
	raw, ok := conn.(liveFrameConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("live sideband transport does not support raw frames")
	}
	return raw, nil
}

// A shared Redis directory does not confer the right to take another
// region's controller. An upstream Key may be absent, so pin the handoff.
func (s *OpenAIGatewayService) liveMediaAuthority() string {
	cache, _ := s.liveConcurrencyCache()
	if media, ok := cache.(LiveMediaFinalizer); ok {
		return media.LiveMediaAuthority()
	}
	return ""
}

func (s *OpenAIGatewayService) GetLiveCallForIdentity(
	ctx context.Context,
	callID string,
	identity LiveCallIdentity,
) (*LiveCallRecord, error) {
	store, err := s.liveStore()
	if err != nil {
		return nil, err
	}
	record, err := store.GetLiveCall(ctx, hashLiveCallID(callID))
	if err != nil {
		return nil, err
	}
	if record.CallID != callID ||
		record.APIKeyID != identity.APIKeyID ||
		record.UserID != identity.UserID ||
		record.GroupID != liveGroupID(identity.GroupID) ||
		!apiKeyAllowsAccountID(ctx, record.AccountID) {
		return nil, ErrLiveIdentityMismatch
	}
	if record.Controller == LiveControllerClosed || record.MediaAuthority != s.liveMediaAuthority() {
		return nil, ErrLiveCallNotFound
	}
	return record, nil
}

// ProxyLiveSideband 让认证后的客户端接管控制连接；媒体始终不经过这里。
func (s *OpenAIGatewayService) ProxyLiveSideband(
	ctx context.Context,
	record *LiveCallRecord,
	downstream *coderws.Conn,
) error {
	if record == nil || downstream == nil || record.MediaAuthority != s.liveMediaAuthority() {
		return ErrLiveCallNotFound
	}
	store, err := s.liveStore()
	if err != nil {
		return err
	}
	owner := uuid.NewString()
	claimed, err := store.ClaimLiveController(ctx, record.CallHash, LiveControllerProxy, owner)
	if err != nil {
		return err
	}
	if !claimed {
		return ErrLiveControllerChanged
	}

	// observer 轮询到接管状态后会关闭旧控制连接；同一个 call 可重新加入。
	time.Sleep(liveObserverPollInterval)
	upstream, err := s.dialLiveSideband(ctx, record)
	if err != nil {
		_, _ = store.ReleaseLiveController(context.Background(), record.CallHash, owner)
		go s.observeLiveCall(record)
		return err
	}
	defer func() { _ = upstream.Close() }()
	downstream.SetReadLimit(openAIWSMessageReadLimitBytes)

	proxyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 2)
	go func() {
		for {
			messageType, payload, readErr := downstream.Read(proxyCtx)
			if readErr != nil {
				errCh <- readErr
				return
			}
			if writeErr := upstream.WriteFrame(proxyCtx, messageType, payload); writeErr != nil {
				errCh <- writeErr
				return
			}
		}
	}()
	go func() {
		for {
			messageType, payload, readErr := upstream.ReadFrame(proxyCtx)
			if readErr != nil {
				errCh <- liveSidebandReadError(readErr)
				return
			}
			ended := s.acceptLiveEndFrame(record, messageType, payload)
			writeErr := downstream.Write(proxyCtx, messageType, payload)
			if ended {
				errCh <- errLiveUpstreamSessionEnded
				return
			}
			if writeErr != nil {
				errCh <- writeErr
				return
			}
		}
	}()

	runErr := s.runLiveController(proxyCtx, record, upstream, errCh)
	cancel()
	_, _ = store.ReleaseLiveController(context.Background(), record.CallHash, owner)
	if liveSessionEnded(runErr) || !time.Now().Before(record.ExpiresAt) {
		if !errors.Is(runErr, errLiveUpstreamSessionEnded) {
			s.finalizeLiveCall(record, false)
		}
		return runErr
	}
	go s.observeLiveCall(record)
	return runErr
}

// liveSessionEnded 判断控制连接的退出原因是否意味着会话已终结（应 finalize：写
// usage log 并释放租约），而不是可以交给 observer 重连的临时错误。
//
// ErrLiveUnavailable 在控制循环里只会来自租约续租失败。RefreshLiveLease 的 Lua 在
// leaseID 被 GC 后不会重新写入，重连也拿不回并发槽 —— 若按临时错误重试，会话会以
// 约 1 秒一轮的节奏空转到 ExpiresAt，期间持着上游连接却不计入任何并发限制。
func liveSessionEnded(err error) bool {
	return errors.Is(err, ErrLiveCallNotFound) ||
		errors.Is(err, ErrLiveUnavailable) ||
		errors.Is(err, context.DeadlineExceeded)
}

func (s *OpenAIGatewayService) runLiveController(
	ctx context.Context,
	record *LiveCallRecord,
	upstream liveFrameConn,
	errCh <-chan error,
) error {
	refreshTicker := time.NewTicker(liveLeaseRefreshInterval)
	defer refreshTicker.Stop()
	maxTimer := time.NewTimer(time.Until(record.ExpiresAt))
	defer maxTimer.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case err := <-errCh:
			return err
		case <-maxTimer.C:
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = upstream.WriteFrame(closeCtx, coderws.MessageText, []byte(`{"type":"session.close"}`))
			cancel()
			return context.DeadlineExceeded
		case <-refreshTicker.C:
			if !s.refreshLiveLease(record) {
				return ErrLiveUnavailable
			}
		}
	}
}

func (s *OpenAIGatewayService) observeLiveCall(record *LiveCallRecord) {
	if record == nil || record.MediaAuthority != s.liveMediaAuthority() {
		return
	}
	store, err := s.liveStore()
	if err != nil {
		return
	}
	owner := uuid.NewString()
	claimed, claimErr := store.ClaimLiveController(context.Background(), record.CallHash, LiveControllerObserver, owner)
	if claimErr != nil {
		// store 报错时无法确认控制权归属，不能静默退出：若 claim 实际已生效而
		// observer 消失，租约与 usage log 都会丢。兜底 finalize 是幂等的，即使
		// 控制权在他人手上也只会在到期后落一次库。
		s.finalizeLiveCallAfterExpiry(record)
		return
	}
	if !claimed {
		return
	}
	storeErrStreak := 0
	for {
		latest, getErr := store.GetLiveCall(context.Background(), record.CallHash)
		if getErr != nil {
			// 记录已被清理（closed TTL 到期）不是故障，直接退出。
			if errors.Is(getErr, ErrLiveCallNotFound) {
				return
			}
			// store 抖动不等于控制权被接管：有限次重试；仍失败则按
			// record.ExpiresAt 兜底 finalize，保证 usage log 与租约释放不丢。
			storeErrStreak++
			if storeErrStreak >= liveObserverStoreRetryLimit {
				s.finalizeLiveCallAfterExpiry(record)
				return
			}
			time.Sleep(liveObserverStoreRetryInterval)
			continue
		}
		storeErrStreak = 0
		if latest.Controller != LiveControllerObserver || latest.ControllerOwner != owner || latest.LeaseID != record.LeaseID || latest.MediaAuthority != record.MediaAuthority {
			return
		}
		record = latest
		if !time.Now().Before(record.ExpiresAt) {
			s.finalizeLiveCall(record, false)
			return
		}
		upstream, dialErr := s.dialLiveSideband(context.Background(), record)
		if dialErr != nil {
			if !s.waitForLiveObserverRetry(record) {
				return
			}
			continue
		}
		runErr := s.runLiveObserverConnection(record, upstream)
		_ = upstream.Close()
		if errors.Is(runErr, ErrLiveControllerChanged) {
			return
		}
		if liveSessionEnded(runErr) {
			if !errors.Is(runErr, errLiveUpstreamSessionEnded) {
				s.finalizeLiveCall(record, false)
			}
			return
		}
		if !s.waitForLiveObserverRetry(record) {
			return
		}
	}
}

// The upstream frame is the receipt. A failed downstream write, a later EOF
// or cancellation of the caller must not replace it with a local disconnect.
func (s *OpenAIGatewayService) acceptLiveEndFrame(record *LiveCallRecord, kind coderws.MessageType, payload []byte) bool {
	if kind != coderws.MessageText {
		return false
	}
	event := gjson.GetBytes(payload, "type").String()
	if (event != "session.closed" && event != "session.ended") || !gjson.ValidBytes(payload) {
		return false
	}
	s.finalizeLiveCall(record, true)
	return true
}

// A proxy may take over and leave a new observer while the old dial is
// pending. Checking the role alone would mistake the new claim for our own.
func checkLiveObserver(store LiveCallStore, record *LiveCallRecord) error {
	ctx, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	defer cancel()
	controller, owner, err := store.GetLiveController(ctx, record.CallHash)
	if errors.Is(err, context.DeadlineExceeded) {
		// A slow directory lookup is retryable, not the media lifetime timer.
		return errors.New("live observer ownership lookup timed out")
	}
	if err != nil {
		return err
	}
	if controller != LiveControllerObserver || owner != record.ControllerOwner {
		return ErrLiveControllerChanged
	}
	return nil
}

func (s *OpenAIGatewayService) runLiveObserverConnection(record *LiveCallRecord, upstream liveFrameConn) error {
	store, err := s.liveStore()
	if err != nil {
		return err
	}
	if err := checkLiveObserver(store, record); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		for {
			messageType, payload, err := upstream.ReadFrame(ctx)
			if err != nil {
				errCh <- liveSidebandReadError(err)
				return
			}
			if s.acceptLiveEndFrame(record, messageType, payload) {
				errCh <- errLiveUpstreamSessionEnded
				return
			}
		}
	}()
	refreshTicker := time.NewTicker(liveLeaseRefreshInterval)
	defer refreshTicker.Stop()
	controllerTicker := time.NewTicker(liveObserverPollInterval)
	defer controllerTicker.Stop()
	maxTimer := time.NewTimer(time.Until(record.ExpiresAt))
	defer maxTimer.Stop()
	for {
		select {
		case err := <-errCh:
			if !errors.Is(err, errLiveUpstreamSessionEnded) {
				if changed := checkLiveObserver(store, record); changed != nil {
					return changed
				}
			}
			return err
		case <-controllerTicker.C:
			if err := checkLiveObserver(store, record); err != nil {
				return err
			}
		case <-refreshTicker.C:
			if err := checkLiveObserver(store, record); err != nil {
				return err
			}
			if !s.refreshLiveLease(record) {
				return ErrLiveUnavailable
			}
		case <-maxTimer.C:
			if err := checkLiveObserver(store, record); err != nil {
				return err
			}
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = upstream.WriteFrame(closeCtx, coderws.MessageText, []byte(`{"type":"session.close"}`))
			closeCancel()
			return context.DeadlineExceeded
		}
	}
}

func (s *OpenAIGatewayService) waitForLiveObserverRetry(record *LiveCallRecord) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	<-timer.C
	store, err := s.liveStore()
	if err != nil {
		return false
	}
	getErr := checkLiveObserver(store, record)
	if getErr != nil && !errors.Is(getErr, ErrLiveCallNotFound) && !errors.Is(getErr, ErrLiveControllerChanged) {
		// store 报错不等于控制权被接管：返回 true 交回 observeLiveCall 循环顶部，
		// 由它对 store 故障做有限次重试与 ExpiresAt 兜底 finalize。在这里返回
		// false 会让 Redis 抖动时会话静默结束、不留记录。
		return true
	}
	// 过期不在此处判定：返回 true 让调用方回到循环顶部的过期分支，由它 finalize
	// （写 usage log + 释放租约）。在这里直接返回 false 会让会话静默结束、不留记录。
	return getErr == nil
}

// finalizeLiveCallAfterExpiry 是 store 持续报错、observer 无法继续观察时的兜底：
// 等到会话最长时限 ExpiresAt 再 finalize，保证 usage log 与租约释放最迟在会话到期
// 时完成。MarkLiveCallClosed 的 first 语义保证与其他恢复路径不会重复落库。
func (s *OpenAIGatewayService) finalizeLiveCallAfterExpiry(record *LiveCallRecord) {
	if record == nil {
		return
	}
	if wait := time.Until(record.ExpiresAt); wait > 0 {
		time.Sleep(wait)
	}
	s.finalizeLiveCall(record, false)
}

func (s *OpenAIGatewayService) refreshLiveLease(record *LiveCallRecord) bool {
	cache, err := s.liveConcurrencyCache()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	defer cancel()
	refreshed, err := cache.RefreshLiveLease(ctx, record.AccountID, record.UserID, record.APIKeyID, record.LeaseID)
	if err != nil || !refreshed {
		return false
	}
	if record.UpstreamKeyLease != nil {
		authority, ok := s.httpUpstream.(PersistentUpstreamKeyConcurrency)
		return ok && authority.CheckPersistentUpstreamKeySlots(ctx, record.UpstreamKeyLease) == nil
	}
	return true
}

func (s *OpenAIGatewayService) releaseLiveLease(accountID, userID, apiKeyID int64, leaseID string) {
	cache, err := s.liveConcurrencyCache()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	defer cancel()
	_ = cache.ReleaseLiveLease(ctx, accountID, userID, apiKeyID, leaseID)
}

// The return value identifies the owner, not success. Never run the Redis
// fallback after an ambiguous SQL commit.
func (s *OpenAIGatewayService) finishRegionalLiveMedia(record *LiveCallRecord, confirmed bool) bool {
	cache, _ := s.liveConcurrencyCache()
	media, regional := cache.(LiveMediaFinalizer)
	if !regional {
		return false
	}
	// Only this idempotent operation is retried, not the POST or settlement.
	// Split the existing timeout so a short SQL lock need not leak a seat.
	deadline, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	defer cancel()
	attempt, stop := context.WithTimeout(deadline, liveRedisOperationTimeout/2)
	err := media.FinishLiveMedia(attempt, record, confirmed)
	stop()
	if err == nil {
		return true
	}
	if err = media.FinishLiveMedia(deadline, record, confirmed); err != nil {
		logger.L().Warn("openai_live_media_cleanup_failed", zap.Int64("account_id", record.AccountID), zap.Bool("confirmed", confirmed), zap.Error(err))
	}
	return true
}

func (s *OpenAIGatewayService) finalizeLiveCall(record *LiveCallRecord, upstreamEnded bool) {
	if record == nil {
		return
	}
	// A Redis outage must not discard an upstream receipt. Regional SQL
	// also owns the exact persistent Key member on confirmed termination.
	regional := s.finishRegionalLiveMedia(record, upstreamEnded)
	// Local expiry, controller loss and a sent close frame do not prove the
	// directly connected media session stopped. Only confirmed upstream closure
	// releases its persistent member; unknown sessions require reconciliation.
	if !regional && upstreamEnded && record.UpstreamKeyLease != nil {
		if authority, ok := s.httpUpstream.(PersistentUpstreamKeyConcurrency); ok {
			releaseCtx, releaseCancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
			_ = authority.ReleasePersistentUpstreamKeySlots(releaseCtx, record.UpstreamKeyLease)
			releaseCancel()
		}
	}
	store, err := s.liveStore()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveRedisOperationTimeout)
	first, err := store.MarkLiveCallClosed(ctx, record.CallHash, liveClosedRecordTTL)
	cancel()
	if err != nil {
		return
	}
	if !regional && first {
		s.releaseLiveLease(record.AccountID, record.UserID, record.APIKeyID, record.LeaseID)
	}
	if !first || s.usageLogRepo == nil {
		return
	}
	duration := int(time.Since(record.CreatedAt).Milliseconds())
	if duration < 0 {
		duration = 0
	}
	inboundEndpoint := record.InboundEndpoint
	upstreamEndpoint := "/backend-api/codex/realtime/calls"
	userAgent := record.UserAgent
	ipAddress := record.IPAddress
	billingType := int8(BillingTypeBalance)
	if record.SubscriptionID > 0 {
		billingType = BillingTypeSubscription
	}
	// 只有 Redis 首次关闭成功才写零金额用量。回收席位不触发结算。
	// 这是该会话唯一一次落库机会（MarkLiveCallClosed 已标记 first），失败即永久
	// 丢失，因此走带日志与同步兜底的 writeUsageLogBestEffort（issue #3656）。
	writeUsageLogBestEffort(context.Background(), s.usageLogRepo, &UsageLog{
		Platform:         PlatformOpenAI, // Live admission only accepts OpenAI OAuth accounts.
		UserID:           record.UserID,
		APIKeyID:         record.APIKeyID,
		AccountID:        record.AccountID,
		RequestID:        record.CallHash,
		Model:            record.Model,
		RequestedModel:   record.Model,
		GroupID:          liveOptionalID(record.GroupID),
		SubscriptionID:   liveOptionalID(record.SubscriptionID),
		RateMultiplier:   1,
		BillingType:      billingType,
		RequestType:      RequestTypeLive,
		DurationMs:       &duration,
		UserAgent:        &userAgent,
		IPAddress:        &ipAddress,
		InboundEndpoint:  &inboundEndpoint,
		UpstreamEndpoint: &upstreamEndpoint,
		CreatedAt:        record.CreatedAt,
	}, "service.openai_live")
}
