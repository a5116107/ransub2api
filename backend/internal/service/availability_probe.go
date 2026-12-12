package service

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
)

// AvailabilityProbeResult records one completed answer attempt before grading.
// It is evidence for a future latest-state decision, not scheduling permission.
// The allowlist excludes trace IDs, credentials, routes and upstream error text.
type AvailabilityProbeResult struct {
	route               *QualityRouteEvidence
	identityRoute       *QualityRouteEvidence
	reportedModelStatus string
	Version             int                       `json:"version"`
	Status              string                    `json:"status"`
	Reason              string                    `json:"reason"`
	HTTPStatus          int                       `json:"http_status,omitempty"`
	SemanticStatus      int                       `json:"semantic_status,omitempty"`
	AttemptCount        int                       `json:"attempt_count"`
	StartedAt           time.Time                 `json:"started_at"`
	FinishedAt          time.Time                 `json:"finished_at"`
	Scope               *AvailabilityRequestScope `json:"scope,omitempty"`
}

// RouteEvidenceVersionFor exposes only a version of the private physical
// observation. Public JSON cannot supply or restore this forwarding proof.
func (p *AvailabilityProbeResult) RouteEvidenceVersionFor(accountID int64, fingerprint [32]byte) int {
	if p == nil || p.Scope == nil || p.identityRoute == nil {
		return 0
	}
	route := p.identityRoute
	if route.Version != QualityRouteEvidenceVersion || route.AccountID != accountID || route.Fingerprint != hex.EncodeToString(fingerprint[:]) {
		return 0
	}
	connection := AvailabilityConnectionScope(&Account{AuthConnectionID: route.ConnectionID, AuthConnectionRevision: route.ConnectionRevision})
	if connection != p.Scope.ConnectionScope {
		return 0
	}
	return route.Version
}

type availabilityProbeSnapshotKey struct{}

// An internal-only scheduled probe target; never accepted from request JSON or
// stored in the public result history.
type availabilityProbeConnectionKey struct{}

type availabilityProbeConnection struct {
	accountID    int64
	connectionID string
}

func withAvailabilityProbeConnection(ctx context.Context, accountID int64, connectionID string) context.Context {
	return context.WithValue(ctx, availabilityProbeConnectionKey{}, availabilityProbeConnection{accountID: accountID, connectionID: connectionID})
}

type availabilityProbeObservation struct {
	route          *QualityRouteEvidence
	identityRoute  *QualityRouteEvidence
	reportedModel  *upstreamResponseModelObserver
	snapshot       *requesttiming.Snapshot
	semanticStatus int
	scope          *AvailabilityRequestScope
	scopeAttempt   int
}

func observeAvailabilityOpenAIResponse(ctx context.Context, payload []byte, eventType string) {
	observation, _ := ctx.Value(availabilityProbeSnapshotKey{}).(*availabilityProbeObservation)
	if observation == nil {
		return
	}
	if observation.reportedModel == nil {
		observation.reportedModel = &upstreamResponseModelObserver{}
	}
	observation.reportedModel.ObserveOpenAI(payload, eventType)
}

func availabilityReportedModelStatus(scope *AvailabilityRequestScope, observer *upstreamResponseModelObserver) string {
	if scope == nil || observer == nil {
		return "unknown"
	}
	switch scope.Protocol {
	case "responses_http", "chat_http", "responses_ws_v2":
	default:
		return "unknown"
	}
	if observer.Conflict() {
		return "conflict"
	}
	reported := strings.TrimSpace(observer.Model())
	requested := strings.TrimSpace(scope.Model)
	// The shared observer bounds model names by truncating. A boundary-length
	// value cannot prove exact equality, so it stays unknown here.
	if !billingDeclarationToken(reported, upstreamResponseModelMaxLength-1) || !billingDeclarationToken(requested, upstreamResponseModelMaxLength-1) {
		return "unknown"
	}
	if reported == requested {
		return "match"
	}
	return "mismatch"
}

func observeAvailabilityProbeFailure(ctx context.Context, payload []byte, message string) {
	if observation, ok := ctx.Value(availabilityProbeSnapshotKey{}).(*availabilityProbeObservation); ok {
		observation.semanticStatus = openAIStreamFailedEventSemanticStatus(payload, message)
	}
}

// Reuse the request's existing collector for each WS attempt, including pooled
// connections. A handshake alone never publishes a passing capability: the
// actual bound socket must accept the exact business frame and finish its answer.
func beginAvailabilityWSProbe(ctx context.Context, account *Account, target string) (context.Context, func(*openAIWSConn, any), func(error)) {
	observation, _ := ctx.Value(availabilityProbeSnapshotKey{}).(*availabilityProbeObservation)
	if observation == nil {
		return ctx, func(*openAIWSConn, any) {}, func(error) {}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ctx, func(*openAIWSConn, any) {}, func(error) {}
	}
	request, trace := requesttiming.StartAttempt(request, account.ID, 0)
	observation.scope, observation.scopeAttempt, observation.semanticStatus, observation.route, observation.identityRoute, observation.reportedModel = nil, trace.Number(), 0, nil, nil, nil
	ctx = request.Context()
	sent := false
	return ctx, func(conn *openAIWSConn, payload any) {
			if conn == nil {
				return
			}
			wire, ok := conn.ws.(*coderOpenAIWSClientConn)
			if !ok {
				return // An opaque adapter's WriteJSON is not physical evidence.
			}
			sent = true
			requesttiming.Stage(ctx, "request_written")
			if trace.Number() == 0 || conn.turnBinding == nil || conn.turnBinding.availability == nil {
				return
			}
			binding := conn.turnBinding.availability
			if binding.requestHash == ([32]byte{}) || wire.availabilityHandshakeHash != binding.requestHash {
				return
			}
			observation.scope = binding.scope(account, payload)
			if observation.scope != nil && binding.route != nil && wire.timezoneProxy == binding.proxy {
				observation.route = binding.route
				observation.identityRoute = binding.route
			}
		}, func(err error) {
			if sent {
				trace.Response(&http.Response{StatusCode: http.StatusSwitchingProtocols}, err)
				return
			}
			var dial *openAIWSDialError
			if errors.As(err, &dial) && (dial.networkAttempted || dial.StatusCode > 0) {
				if dial.networkAttempted {
					requesttiming.Stage(ctx, "connection_start")
				}
				trace.Response(&http.Response{StatusCode: dial.StatusCode}, dial.Err)
				return
			}
			trace.Response(nil, nil) // Local admission/queue failures are not network evidence.
		}
}

func availabilityProbeResult(started, finished time.Time, observation *availabilityProbeObservation, complete, captureLimited bool, ctxErr error) *AvailabilityProbeResult {
	result := &AvailabilityProbeResult{Version: 1, Status: "inconclusive", Reason: "not_observed", StartedAt: started, FinishedAt: finished}
	if observation == nil || observation.snapshot == nil {
		return result
	}
	snapshot := observation.snapshot
	var last *requesttiming.Attempt
	for i := range snapshot.Attempts {
		attempt := &snapshot.Attempts[i]
		if attempt.Kind == "egress" {
			// Native WS records a logical response wrapper plus its concrete
			// probe attempt. Count the latter once, not both as a replay.
			logicalWS := false
			if attempt.Route.Upstream == "websocket" {
				for _, child := range snapshot.Attempts {
					if child.Kind == "egress" && child.Parent == attempt.Number && child.AccountID == attempt.AccountID {
						logicalWS = true
						break
					}
				}
			}
			if logicalWS {
				continue
			}
			result.AttemptCount++
			last = attempt
		}
	}
	if snapshot.Truncated {
		result.Reason = "truncated_evidence"
		return result
	}
	if last == nil {
		return result
	}
	if observation.scopeAttempt == last.Number && observation.scope != nil {
		scope := *observation.scope
		result.Scope = &scope
		if complete {
			result.reportedModelStatus = availabilityReportedModelStatus(result.Scope, observation.reportedModel)
		}
		if observation.route != nil && observation.route.AccountID == last.AccountID && qualityRouteAttemptObserved(snapshot, last, scope.Protocol) {
			copy := *observation.route
			result.route = &copy
		}
		if observation.identityRoute != nil && observation.identityRoute.AccountID == last.AccountID && qualityRouteAttemptObserved(snapshot, last, scope.Protocol) {
			copy := *observation.identityRoute
			result.identityRoute = &copy
		}
	}
	result.HTTPStatus = last.Status
	status := last.Status
	if observation.semanticStatus != 0 {
		result.SemanticStatus = observation.semanticStatus
		status = observation.semanticStatus
	}
	if complete && snapshot.Outcome == "success" && (status >= 300 || last.Error != "") {
		result.Reason = "conflicting_evidence"
		return result
	}
	switch {
	case status >= 500 && status <= 599:
		result.Status, result.Reason = "fail", "upstream_error"
		return result
	case status == 401:
		result.Status, result.Reason = "fail", "authentication_rejected"
		return result
	case status == 408:
		result.Status, result.Reason = "fail", "upstream_timeout"
		return result
	case status == 429:
		result.Status, result.Reason = "fail", "rate_limited"
		return result
	case status >= 300:
		result.Reason = "request_rejected"
		return result
	}
	if captureLimited {
		result.Reason = "capture_limited"
		return result
	}
	if errors.Is(ctxErr, context.Canceled) || snapshot.Canceled || snapshot.ClientDisconnect || last.Error == "canceled" {
		result.Reason = "canceled"
		return result
	}
	// An egress error can be a local queue/admission failure. Network activity
	// or an actual response must support a transport failure conclusion.
	physical := last.Status > 0
	for _, attempt := range snapshot.Attempts {
		if attempt.Number != last.Number && (attempt.Kind != "http" || attempt.Parent != last.Number) {
			continue
		}
		for _, event := range []string{"connection_start", "request_written", "response_headers"} {
			if _, ok := attempt.Events[event]; ok {
				physical = true
			}
		}
	}
	if physical && (last.Error == "timeout" || last.Error == "transport_error") {
		result.Status, result.Reason = "fail", "transport_error"
		if last.Error == "timeout" {
			result.Reason = "upstream_timeout"
		}
		return result
	}
	result.Reason = "response_not_confirmed"
	responseOK := last.Status >= 200 && last.Status < 300
	if last.Status == http.StatusSwitchingProtocols && result.Scope != nil && result.Scope.Protocol == "responses_ws_v2" {
		responseOK = true
	}
	if responseOK && last.Error == "" && snapshot.Outcome == "success" && complete {
		result.Status, result.Reason = "pass", "completed_response"
	}
	return result
}

func qualityRouteAttemptObserved(snapshot *requesttiming.Snapshot, last *requesttiming.Attempt, protocol string) bool {
	physical := last
	for _, attempt := range snapshot.Attempts {
		if protocol != "responses_ws_v2" && attempt.Kind == "http" && attempt.Parent == last.Number {
			copy := attempt
			physical = &copy
		}
	}
	_, written := physical.Events["request_written"]
	_, received := physical.Events["first_byte"]
	return written && (received || protocol == "responses_ws_v2")
}
