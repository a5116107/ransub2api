package service

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
)

// QualityRouteEvidenceVersion additionally verifies the final fixed-group
// selector. Version 1 cannot establish a configured group route.
const QualityRouteEvidenceVersion = 2

// QualityRouteEvidence is internal forwarding evidence. Only the repository's
// private result envelope persists it; neither rule JSON nor API results accept
// or expose account/connection fingerprints. It attests to the selected account
// configuration, not the provider's internal route or physical network exit.
// Tool-call observations reuse this existing private envelope; their fixed
// capability scope and measurement hash remain separate from answer quality.
type QualityRouteEvidence struct {
	Version            int       `json:"version"`
	AccountID          int64     `json:"account_id"`
	Fingerprint        string    `json:"fingerprint"`
	ConnectionID       string    `json:"connection_id,omitempty"`
	ConnectionRevision int64     `json:"connection_revision,omitempty"`
	MeasurementHash    string    `json:"measurement_hash"`
	ObservedAt         time.Time `json:"observed_at"`
	FaultVersion       *int64    `json:"fault_version,omitempty"`
	FaultRound         string    `json:"fault_round,omitempty"`
}

type QualityMeasurementRouteValidity struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// MatchesResult binds the private observation to this frozen sample, including
// its original upstream finish time rather than a later grading completion.
func (e *QualityRouteEvidence) MatchesResult(result *ScheduledTestResult) bool {
	if e == nil || (e.Version != 1 && e.Version != QualityRouteEvidenceVersion) || e.AccountID <= 0 || result == nil || result.PelicanConfig == nil {
		return false
	}
	if isUpstreamCachePlan(result.PelicanConfig) {
		return e.matchesCacheProbeResult(result)
	}
	if isModelTracePlan(result.PelicanConfig) {
		return e.matchesModelTraceResult(result)
	}
	if isToolCallPlan(result.PelicanConfig) {
		p := result.PelicanConfig.ToolCallResult
		fingerprint, err := hex.DecodeString(e.Fingerprint)
		return p != nil && p.Version == 1 && p.Scope.valid(p.Model) && p.RuleVersion != nil && !p.RuleVersion.IsZero() &&
			p.ValidForSeconds == result.PelicanConfig.ToolCallEvidenceValidForSeconds &&
			(p.ValidForSeconds == 0 || validMeasurementEvidenceLifetime(p.ValidForSeconds)) &&
			err == nil && len(fingerprint) == 32 && len(e.Fingerprint) == 64 && e.Fingerprint == strings.ToLower(e.Fingerprint) &&
			e.MeasurementHash == toolCallMeasurementHash(result) && !e.ObservedAt.IsZero() &&
			qualityMeasurementSQLTime(e.ObservedAt).Equal(qualityMeasurementSQLTime(result.FinishedAt)) &&
			!result.FinishedAt.Before(result.StartedAt) && !result.StartedAt.IsZero() &&
			e.ConnectionID == "" && e.ConnectionRevision == 0 && e.FaultVersion == nil && e.FaultRound == ""
	}
	m := result.PelicanConfig.QualityMeasurement
	probe := qualityMeasurementProbe(result)
	if m == nil || m.Scope == nil || probe == nil || probe.Scope == nil {
		return false
	}
	measuredScope, observedScope := *m.Scope, *probe.Scope
	measuredScope.ConnectionScope, observedScope.ConnectionScope = "", ""
	fingerprint, err := hex.DecodeString(e.Fingerprint)
	measurementHash, hashErr := hex.DecodeString(e.MeasurementHash)
	return err == nil && len(fingerprint) == 32 && len(e.Fingerprint) == 64 && e.Fingerprint == strings.ToLower(e.Fingerprint) &&
		hashErr == nil && len(measurementHash) == 32 && m.Version == qualityMeasurementVersion && len(m.MeasurementHash) == 64 && measuredScope == observedScope &&
		!m.CompletedAt.Before(m.ObservedAt) && qualityMeasurementSQLTime(m.CompletedAt).Equal(qualityMeasurementSQLTime(result.FinishedAt)) &&
		m.MeasurementHash == e.MeasurementHash && !e.ObservedAt.IsZero() && m.ObservedAt.Equal(e.ObservedAt) &&
		e.ObservedAt.Equal(probe.FinishedAt) &&
		((e.ConnectionID == "" && e.ConnectionRevision == 0) || (e.ConnectionID != "" && e.ConnectionRevision > 0))
}

// Capture before the send. An exact returned Request/body association is still
// required by the existing observer before this candidate becomes evidence.
// OAuth/parent/shadow identities need additional chain proof and stay unknown.
func qualityRouteForRequest(account *Account, request *http.Request, proxy string) *QualityRouteEvidence {
	if account == nil || !account.IsOpenAI() {
		return nil // Other quality protocols still need their own evidence contract.
	}
	return configuredAPIKeyRouteForRequest(account, request, proxy)
}

// Fixed native identity proof shared by quality's existing OpenAI path and the
// manual cache probe. This alone grants neither quality nor dispatch eligibility.
func configuredAPIKeyRouteForRequest(account *Account, request *http.Request, proxy string) *QualityRouteEvidence {
	if account == nil || account.ID <= 0 || (!account.IsOpenAI() && !account.IsAnthropic() && !account.IsGemini()) || account.Type != AccountTypeAPIKey || account.ParentAccountID != nil ||
		request == nil || request.URL == nil || request.URL.User != nil || request.URL.Fragment != "" ||
		(request.Host != "" && !strings.EqualFold(request.Host, request.URL.Host)) ||
		(account.ProxyID != nil && account.Proxy == nil) {
		return nil
	}
	expectedProxy := ""
	if account.Proxy != nil {
		expectedProxy = account.Proxy.URL()
	}
	if proxy != expectedProxy {
		return nil
	}
	identity, valid := availabilityRequestIdentity(request)
	key := account.GetCredential("api_key")
	if !valid || key == "" {
		return nil
	}
	var expectedIdentity [8]string
	expectedIdentity[0] = "Bearer " + key
	if value, ok := account.GetHeaderOverrides()[strings.ToLower(APIKeyGroupHeader)]; ok {
		headers := http.Header{APIKeyGroupHeader: {value}}
		if group, err := ParseAPIKeyRequestGroup(headers); err != nil || group <= 0 {
			return nil
		}
		expectedIdentity[7] = value
	}
	if account.IsAnthropic() {
		headers := make(http.Header)
		setAnthropicAPIKeyAuthHeader(headers, account, key, account.GetBaseURL())
		expectedIdentity[0], expectedIdentity[1] = headers.Get("Authorization"), headers.Get("X-Api-Key")
	} else if account.IsGemini() {
		expectedIdentity[0], expectedIdentity[2] = "", key
		for name := range request.Header {
			if strings.EqualFold(name, "X-Goog-User-Project") || strings.EqualFold(name, "X-Goog-Request-Params") || strings.EqualFold(name, "X-Goog-Api-Version") {
				return nil // The native API-key builder does not configure these routing headers.
			}
		}
	}
	if identity != expectedIdentity {
		return nil // Extra or conflicting identity headers cannot attest this key.
	}
	address := *request.URL
	switch address.Scheme {
	case "ws":
		address.Scheme = "http"
	case "wss":
		address.Scheme = "https"
	case "http", "https":
	default:
		return nil
	}
	endpoint := "/v1/responses"
	if strings.HasSuffix(address.Path, "/chat/completions") {
		endpoint = "/v1/chat/completions"
	}
	expectedURL := buildOpenAIEndpointURL(account.GetOpenAIBaseURL(), endpoint)
	if account.IsAnthropic() {
		if request.Method != http.MethodPost || (request.URL.Scheme != "http" && request.URL.Scheme != "https") {
			return nil
		}
		baseURL := account.GetBaseURL()
		if baseURL == "" {
			baseURL = "https://api.anthropic.com"
		}
		expectedURL = buildAnthropicMessagesURL(baseURL)
	} else if account.IsGemini() {
		if request.Method != http.MethodPost || (request.URL.Scheme != "http" && request.URL.Scheme != "https") {
			return nil
		}
		_, modelAction, ok := strings.Cut(address.Path, "/models/")
		model, action, valid := strings.Cut(modelAction, ":")
		if !ok || !valid || action != "streamGenerateContent" && action != "generateContent" {
			return nil
		}
		baseURL := account.GetCredential("base_url")
		if baseURL == "" {
			baseURL = geminicli.AIStudioBaseURL
		}
		var err error
		expectedURL, err = buildGeminiAIStudioModelActionURL(baseURL, model, action, action == "streamGenerateContent")
		if err != nil {
			return nil
		}
	} else if request.URL.RawQuery != "" {
		return nil
	}
	expected, err := url.Parse(expectedURL)
	if err != nil || expected.User != nil || expected.Fragment != "" || expected.String() != address.String() {
		return nil
	}
	fingerprint, valid := AvailabilityPreparedRouteFingerprint(account)
	if !valid {
		return nil
	}
	return &QualityRouteEvidence{Version: QualityRouteEvidenceVersion, AccountID: account.ID, Fingerprint: hex.EncodeToString(fingerprint[:]),
		ConnectionID: account.AuthConnectionID, ConnectionRevision: account.AuthConnectionRevision}
}
