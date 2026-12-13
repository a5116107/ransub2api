package requesttiming

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/transportdiag"
)

type providerReceipt struct {
	origin, request string
	sentAtUS        int64
}

// ProviderUsageReceipt binds the bill lookup key to one physical response.
// Only digests and the send time are retained in the admin timing record.
type ProviderUsageReceipt struct {
	AccountID             int64  `json:"account_id"`
	SentAtUS              int64  `json:"sent_at_us"`
	OriginHash            string `json:"origin_hash"`
	RequestHash           string `json:"request_hash"`
	CredentialFingerprint string `json:"credential_fingerprint"`
	ModelHash             string `json:"model_hash"`
}

func RecordProviderUsageReceipt(ctx context.Context, originHash, requestHash string, started time.Time) {
	tr, _ := ctx.Value(attemptKey{}).(*Trace)
	tr.update(func(a *Attempt) {
		if a.Kind == "http" && a.EndMS == nil {
			a.providerReceipt = &providerReceipt{origin: originHash, request: requestHash, sentAtUS: started.UnixMicro()}
		}
	})
}

func DeriveProviderUsageReceipt(s Snapshot) *ProviderUsageReceipt {
	if s.Version != 1 || s.Truncated || s.FinalResponseAttempt <= 0 || len(s.Attempts) == 0 || len(s.Attempts) > 32 {
		return nil
	}
	a, ok := finalContentAttempt(s)
	if !ok || a.Kind != "http" || a.Status < 200 || a.Status >= 300 || a.Error != "" || a.EndMS == nil || a.AccountID <= 0 || a.providerReceipt == nil {
		return nil
	}
	credential, request := a.UpstreamCredential, a.UpstreamRequest
	if credential == nil || credential.Status != "observed" || credential.Source != "http_transport_handoff" ||
		request == nil || request.Status != "observed" || request.Source != "http_transport_body" || request.Model == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(request.Model))
	return &ProviderUsageReceipt{
		AccountID: a.AccountID, SentAtUS: a.providerReceipt.sentAtUS, OriginHash: a.providerReceipt.origin,
		RequestHash: a.providerReceipt.request, CredentialFingerprint: credential.Fingerprint, ModelHash: hex.EncodeToString(digest[:]),
	}
}

// StartResponseAttempt observes one logical non-HTTP response, independently of
// connection reuse or handshake/write routes. It installs no httptrace hooks.
func StartResponseAttempt(ctx context.Context, accountID, proxyID int64, route transportdiag.Route) (context.Context, *Trace) {
	c := From(ctx)
	if c == nil {
		return ctx, nil
	}
	c.mu.Lock()
	if c.finished || len(c.data.Attempts) >= 32 {
		c.data.Truncated = true
		c.mu.Unlock()
		return ctx, nil
	}
	index := len(c.data.Attempts)
	c.data.Attempts = append(c.data.Attempts, Attempt{Route: route, Kind: "egress", Number: index + 1, AccountID: accountID, ProxyID: proxyID, StartMS: c.offset(c.now()), Events: map[string]float64{}})
	c.data.FinalResponseAttempt = index + 1
	c.mu.Unlock()
	t := &Trace{c: c, index: index, logicalResponse: true}
	return context.WithValue(ctx, attemptKey{}, t), t
}

// FinishResponseAttempt ends a logical response once, without inventing HTTP
// response headers, EOF, or socket first-byte evidence. A deferred fallback can
// safely call it after the terminal path has already completed the attempt.
func (t *Trace) FinishResponseAttempt(err error, terminal string) {
	if t == nil {
		return
	}
	t.update(func(a *Attempt) {
		if a.EndMS != nil {
			return
		}
		now := t.c.offset(t.c.now())
		a.EndMS = &now
		if err != nil {
			a.Error = errorKind(err)
		}
		if terminal != "" {
			a.Terminal = terminal
			if _, seen := a.Events["terminal"]; !seen {
				a.Events["terminal"] = now
			}
		}
	})
}
