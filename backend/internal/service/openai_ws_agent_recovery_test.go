package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAI409WSUnsentTurnBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		turn int
		want bool
	}{
		{"disabled_account", denyOpenAITurn("account_ineligible"), 2, true},
		{"route_changed", denyOpenAITurn("account_binding_changed"), 3, true},
		{"initial_warmup", denyOpenAITurn("account_ineligible"), 1, false},
		{"quota", denyOpenAITurn("account_runtime_blocked"), 2, false},
		{"model_policy", denyOpenAITurn("model_not_allowed_in_group"), 2, false},
		{"store_failure", denyOpenAITurn("latest_state_unavailable"), 2, false},
		{"unknown_write", errors.New("upstream write outcome unknown"), 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"type":"response.create","input":"private-current-task"}`)
			err := openAIWSUnsentTurn(tc.err, body, "gpt-5.1", tc.turn)
			body[0] = '!'
			current, model, turn, ok := OpenAIWSUnsentTurnPayload(err)
			require.Equal(t, tc.want, ok)
			require.NotContains(t, err.Error(), "private-current-task")
			if ok {
				require.True(t, gjson.ValidBytes(current), "the rejected current frame must be an independent snapshot")
				require.Equal(t, "gpt-5.1", model)
				require.Equal(t, tc.turn, turn)
				current[0] = '!'
				again, _, _, _ := OpenAIWSUnsentTurnPayload(err)
				require.True(t, gjson.ValidBytes(again))
			}
		})
	}
}

func TestOpenAIWSUnsentResponseOwnerRequiresKnownDifferentProducer(t *testing.T) {
	for _, tc := range []struct {
		name       string
		owner      bool
		same       bool
		storeFails bool
		manager    bool
		reason     string
		validBody  bool
		want       bool
	}{
		{"different_producer", true, false, false, true, "http_continuation_scope_changed", true, true},
		{"same_producer_scope_change", true, true, false, true, "http_continuation_scope_changed", true, false},
		{"unknown_producer", false, false, false, true, "http_continuation_scope_changed", true, false},
		{"store_failure", false, false, true, true, "http_continuation_scope_changed", true, false},
		{"recovery_unbound", true, false, false, false, "http_continuation_scope_changed", true, false},
		{"unavailable_not_scope_change", true, false, false, true, "http_continuation_unavailable", true, false},
		{"invalid_source", true, false, false, true, "http_continuation_scope_changed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			if tc.storeFails {
				svc.cache = &stubGatewayCache{}
			}
			producer := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			selected := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			if tc.same {
				selected = producer
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Set("api_key", &APIKey{ID: 201, UserID: 101, GroupID: int64Ptr(17)})
			SetOpenAIResponseOwner(c, 101, 201, "resp_owner_fixture")
			ctx := context.Background()
			if tc.manager {
				ctx = context.WithValue(ctx, openAIWSAgentRecoveryKey{}, &openAIWSAgentRecovery{})
			}
			if tc.owner {
				owner := OpenAIResponseOwner{UserID: 101, APIKeyID: 201, Scope: openAIWSContinuationScope(producer, "gpt-5.1", "")}
				require.NoError(t, svc.getOpenAIWSStateStore().BindResponseOwner(ctx, 17, "resp_owner_fixture", owner, time.Minute))
			}
			body := []byte(`{"model":"gpt-5.1","previous_response_id":"resp_owner_fixture","input":"current frame"}`)
			source := append([]byte(nil), body...)
			if !tc.validBody {
				source = []byte("invalid")
			}
			err := svc.openAIWSUnsentResponseOwnerTurn(ctx, c, selected, denyOpenAITurn(tc.reason), source, body, "gpt-5.1", 2)
			payload, model, turn, retry := OpenAIWSUnsentTurnPayload(err)
			require.Equal(t, tc.want, retry)
			if retry {
				require.Equal(t, source, payload)
				require.Equal(t, "gpt-5.1", model)
				require.Equal(t, 2, turn)
				require.True(t, OpenAIWSUnsentTurnKeepsAccount(err))
			}
		})
	}
}

func issue715WSManager(t *testing.T, svc *OpenAIGatewayService, parent context.Context) (*openAIWSAgentRecovery, *gin.Context, *Account) {
	t.Helper()
	c, _ := newTurnStateTestContext(t, 715, "fixture-session")
	c.Set("api_key", &APIKey{ID: 715, GroupID: int64Ptr(715)})
	ctx := svc.WithOpenAIWSAgentRecovery(parent, c, []byte(`{"model":"gpt-6-astra","input":[]}`), "fixture-session", "gpt-6-astra")
	return newOpenAIWSAgentRecovery(svc, ctx, c), c, &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
}

func issue715WSBegin(t *testing.T, manager *openAIWSAgentRecovery, account *Account, source string, mode string) error {
	t.Helper()
	return manager.beginSocket(account, []byte(source), []byte(source), "wss://native.example/v1/responses", http.Header{"Authorization": {"Bearer fixture"}}, mode)
}

func TestIssue715WSOwnerPublishedInsideTerminalDeliveryFence(t *testing.T) {
	for _, outcome := range []string{"completed", "write_failed", "canceled"} {
		t.Run(outcome, func(t *testing.T) {
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, c, account := issue715WSManager(t, svc, ctx)
			c.Set("api_key", &APIKey{ID: 715, UserID: 716, GroupID: int64Ptr(715)})
			SetOpenAIResponseOwner(c, 716, 715, "")
			source := `{"model":"gpt-6-astra","service_tier":"priority","input":[]}`
			ctx = svc.WithOpenAIWSAgentRecovery(ctx, c, []byte(source), "fixture-session", "gpt-6-astra")
			manager := newOpenAIWSAgentRecovery(svc, ctx, c)
			defer manager.abort()
			require.NoError(t, issue715WSBegin(t, manager, account, source, "ctx_pool"))
			creation := manager.creationScope
			require.True(t, creation.valid())
			require.Equal(t, int64(716), manager.request.userID)
			require.Equal(t, int64(715), manager.request.keyID)
			account.Credentials = map[string]any{"api_key": "changed-after-send"}
			finish := manager.finish
			manager.finish = func(completed bool) {
				owner, found, err := svc.getOpenAIWSStateStore().GetResponseOwner(t.Context(), 715, "resp_delivery_fence")
				require.NoError(t, err)
				require.Equal(t, outcome == "completed", found)
				if found {
					require.Equal(t, OpenAIResponseOwner{UserID: 716, APIKeyID: 715, Scope: creation}, owner)
				}
				finish(completed)
			}
			err := manager.write([]byte(`{"type":"response.completed","response":{"id":"resp_delivery_fence","status":"completed","output":[]}}`), func() error {
				_, found, err := svc.getOpenAIWSStateStore().GetResponseOwner(t.Context(), 715, "resp_delivery_fence")
				require.NoError(t, err)
				require.False(t, found, "unconfirmed writes must not publish continuation ownership")
				if outcome == "write_failed" {
					return errors.New("fixture write failure")
				}
				if outcome == "canceled" {
					cancel()
				}
				return nil
			})
			if outcome == "write_failed" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestIssue715WSActualDeliveryFence(t *testing.T) {
	item := gjson.Get(issue715OpaqueBody, "input.0").Raw
	for _, outcome := range []string{"commit", "error", "cancel", "incomplete", "early_only", "eof", "items_then_terminal"} {
		t.Run(outcome, func(t *testing.T) {
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			manager, _, account := issue715WSManager(t, svc, parent)
			defer manager.abort()
			require.NoError(t, issue715WSBegin(t, manager, account, `{"model":"gpt-6-astra","input":[]}`, "ctx_pool"))
			terminal := `{"type":"response.completed","response":{"id":"resp_fixture_ws715","status":"completed","output":[` + item + `]}}`
			if outcome == "incomplete" {
				terminal = strings.ReplaceAll(strings.ReplaceAll(terminal, "response.completed", "response.incomplete"), `"status":"completed"`, `"status":"incomplete"`)
			}
			if outcome == "early_only" || outcome == "eof" || outcome == "items_then_terminal" {
				terminal = `{"type":"response.output_item.done","item":` + item + `}`
			}
			writes := 0
			err := manager.write([]byte(terminal), func() error {
				writes++
				require.Len(t, manager.request.delivery.keys, 1, "real write must observe a prior exposure reservation")
				for key := range manager.request.delivery.keys {
					short, stop := context.WithTimeout(context.Background(), time.Millisecond)
					_, _, err := svc.awaitOpenAIAgentRecovery(short, nil, &svc.agentMessageRecovery, key)
					stop()
					require.Error(t, err, "write in progress is never a successful grant")
				}
				if outcome == "cancel" {
					cancel()
				}
				if outcome == "error" {
					return errors.New("fixture socket write failed")
				}
				return nil
			})
			if outcome == "error" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if outcome == "items_then_terminal" {
				require.NoError(t, manager.write([]byte(`{"type":"response.completed","response":{"id":"resp_fixture_ws715","status":"completed","output":[]}}`), func() error { writes++; return nil }))
			}
			manager.abort() // also covers upstream EOF before a successful terminal
			for key := range manager.request.delivery.keys {
				binding, found, err := svc.awaitOpenAIAgentRecovery(context.Background(), nil, &svc.agentMessageRecovery, key)
				if outcome == "commit" || outcome == "items_then_terminal" {
					require.NoError(t, err)
					require.True(t, found)
					require.Empty(t, binding.pending)
					owner, err := svc.getOpenAIWSStateStore().GetResponseAccount(context.Background(), 715, "resp_fixture_ws715")
					require.NoError(t, err)
					require.Equal(t, int64(1), owner)
				} else {
					require.Error(t, err, "failed delivery must retain a rejection fence")
				}
			}
			require.Positive(t, writes)
			require.False(t, OpenAIWSAgentRecoveryCanRetry(manager.ctx), "an exposed task cannot be automatically replayed")
		})
	}
}

func TestIssue715WSFinalSendRechecksBinding(t *testing.T) {
	for _, mutation := range []string{"same", "account", "credentials", "adapter", "previous", "lost", "expired"} {
		t.Run(mutation, func(t *testing.T) {
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			manager, _, account := issue715WSManager(t, svc, context.Background())
			defer manager.abort()
			require.NoError(t, issue715WSBegin(t, manager, account, `{"model":"gpt-6-astra","input":[]}`, "ctx_pool"))
			item := gjson.Get(issue715OpaqueBody, "input.0").Raw
			require.NoError(t, manager.write([]byte(`{"type":"response.completed","response":{"id":"resp_ws715","status":"completed","output":[`+item+`]}}`), func() error { return nil }))
			body, mode := issue715OpaqueBody, "ctx_pool"
			switch mutation {
			case "account":
				account.ID = 2
			case "credentials":
				account.Credentials = map[string]any{"api_key": "fixture-rotated"}
			case "adapter":
				mode = "passthrough"
			case "previous":
				body = strings.Replace(body, `"input":`, `"previous_response_id":"resp_other_account","input":`, 1)
				require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), 715, "resp_other_account", 2, time.Minute))
			case "lost", "expired":
				svc.agentMessageRecovery.mu.Lock()
				for key, binding := range svc.agentMessageRecovery.bindings {
					if mutation == "lost" {
						delete(svc.agentMessageRecovery.bindings, key)
					} else {
						binding.expiresAt = time.Now().Add(-time.Second)
						svc.agentMessageRecovery.bindings[key] = binding
					}
				}
				svc.agentMessageRecovery.mu.Unlock()
			}
			err := issue715WSBegin(t, manager, account, body, mode)
			if mutation == "same" {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "changed binding must fail before any generation write")
			}
		})
	}
}

func TestIssue715WSBridgeValidatesBuiltPayload(t *testing.T) {
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	manager, _, account := issue715WSManager(t, svc, context.Background())
	defer manager.abort()
	pure := `{"model":"gpt-6-astra","input":[]}`
	newRequest := func(body string) *http.Request {
		req, err := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewBufferString(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer fixture")
		return req
	}
	require.NoError(t, manager.begin(account, []byte(pure), []byte(pure), newRequest(pure), "http_bridge"))
	item := gjson.Get(issue715OpaqueBody, "input.0").Raw
	require.NoError(t, manager.write([]byte(`{"type":"response.completed","response":{"id":"resp_built715","status":"completed","output":[`+item+`]}}`), func() error { return nil }))
	// The bridge's pre-builder payload is intact; the actual request builder
	// has changed an item field. A real provider must never receive this change
	// under an ownership grant for the original client representation.
	built := strings.Replace(issue715OpaqueBody, "fixture envelope", "fixture rewritten envelope", 1)
	err := manager.begin(account, []byte(issue715OpaqueBody), []byte(issue715OpaqueBody), newRequest(built), "http_bridge")
	require.Error(t, err, "bridge must validate actual built HTTP body before granting opaque task admission")
}

func TestOpenAIWSHTTPBridgeUnsentHistoryRefusal(t *testing.T) {
	upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream write")}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	manager, c, account := issue715WSManager(t, svc, t.Context())
	defer manager.abort()
	account.Status, account.Schedulable, account.Concurrency = StatusActive, true, 1
	account.GroupIDs = []int64{715}
	// The socket opened without a pointer. On the next frame the stateless
	// bridge strips it, but there is no verified projection of that history.
	SetOpenAIResponseOwner(c, 716, 715, "")
	payload := []byte(`{"type":"response.create","model":"gpt-6-astra","previous_response_id":"resp_previous","input":"continue"}`)
	ctx := context.WithValue(manager.ctx, openAIWSAgentRecoveryKey{}, manager)
	ctx = context.WithValue(ctx, openAIWSAgentSourceKey{}, payload)
	writes := 0
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(ctx, c, account, "fixture", payload, len(payload),
		"gpt-6-astra", "", "", "", "", 2, func([]byte) error { writes++; return nil })
	require.Nil(t, result)
	var refusal *OpenAIAgentRecoveryError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "wire_changed", refusal.Reason)
	require.NotNil(t, refusal.diagnostic)
	require.Equal(t, "ws_previous_removed", refusal.diagnostic.subreason)
	require.Empty(t, upstream.requests)
	require.Zero(t, writes)
	_, _, _, retry := OpenAIWSUnsentTurnPayload(err)
	require.False(t, retry, "a lost history pointer is not permission to replay")
	require.True(t, OpenAIWSAgentRecoveryBeforeSend(err))
}

func TestIssue854BeforeSendRecoveryGuards(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cause       error
		recoverable bool
	}{
		{"owner_unavailable", &openAIWSOwnerRouteError{cause: openAIAgentRecoveryError("owner_unavailable")}, true},
		{"route_changed", &openAIWSOwnerRouteError{cause: openAIAgentRecoveryError("route_changed")}, true},
		{"late_owner_fence", openAIAgentRecoveryError("owner_unavailable"), false},
		{"route_store_failure", &openAIWSOwnerRouteError{cause: openAIAgentRecoveryError("store_unavailable")}, false},
		{"wire_integrity", openAIAgentRecoveryError("wire_changed"), false},
		{"conflicting_owners", openAIAgentRecoveryError("owner_conflict"), false},
		{"delivery_pending", openAIAgentRecoveryError("delivery_pending"), false},
		{"store_unavailable", openAIAgentRecoveryError("store_unavailable"), false},
		{"lost_known_owner", &openAIWSLostOwnerEvidenceError{cause: openAIAgentRecoveryError("owner_unavailable")}, false},
		{"unknown_send", errors.New("upstream write outcome unknown"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"type":"response.create","input":"private-current-task"}`)
			result := openAIWSUnsentAgentTurn(tc.cause, body, "gpt-5.1", 2)
			body[0] = '!'
			payload, model, turn, ok := OpenAIWSUnsentTurnPayload(result)
			require.Equal(t, tc.recoverable, ok)
			require.Equal(t, tc.recoverable, OpenAIWSUnsentTurnKeepsAccount(result))
			require.NotContains(t, result.Error(), "private-current-task")
			if ok {
				require.True(t, gjson.ValidBytes(payload))
				require.Equal(t, "gpt-5.1", model)
				require.Equal(t, 2, turn)
			}
		})
	}
}
