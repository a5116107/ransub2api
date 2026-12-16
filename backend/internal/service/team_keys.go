package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"math"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const teamCredentialPrefix = "tk_"
const teamDigestPrefix = "tkh_"

var errReservedKey = infraerrors.BadRequest("API_KEY_RESERVED", "Reserved team API key format")

func teamKeyFormat(key, prefix string) bool {
	if len(key) != len(prefix)+64 || !strings.HasPrefix(key, prefix) {
		return false
	}
	_, err := hex.DecodeString(key[len(prefix):])
	return err == nil
}

func isTeamCredential(key string) bool { return teamKeyFormat(key, teamCredentialPrefix) }
func IsTeamKeyDigest(key string) bool  { return teamKeyFormat(key, teamDigestPrefix) }

func teamStoredKey(raw string) string {
	sum := sha256.Sum256([]byte("sub2api:team:v1:" + raw))
	return teamDigestPrefix + hex.EncodeToString(sum[:])
}

// Keep one-time credentials out of the reusable APIKey model and DTO mapper.
type TeamKeyChange struct {
	Key          *APIKey `json:"-"`
	Issued       string  `json:"-"`
	Previous     string  `json:"-"`
	ResetWindows bool    `json:"-"`
}

func (change *TeamKeyChange) Issue() error {
	raw, err := randomAPIKey(teamCredentialPrefix)
	if err != nil {
		return err
	}
	change.Key.Key = teamStoredKey(raw)
	change.Issued = raw
	return nil
}

func (s *APIKeyService) CheckTeamKeyAccess(ctx context.Context, userID int64, create bool) error {
	if s == nil || s.localAuth != nil || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) {
		return ErrTeamsDisabled
	}
	if create {
		return s.checkAPIKeyCreateLimits(ctx, userID)
	}
	return nil
}

func (s *APIKeyService) InvalidateTeamKey(ctx context.Context, change *TeamKeyChange) {
	if !IsTeamKeyDigest(change.Previous) {
		s.InvalidateAuthCacheByKey(ctx, change.Previous)
	}
	if change.ResetWindows && s.rateLimitCacheInvalid != nil {
		_ = s.rateLimitCacheInvalid.InvalidateAPIKeyRateLimit(ctx, change.Key.ID)
	}
}

// Decode the original decimals before converting to the shared APIKey model.
// In particular a tiny positive exponent must never underflow to unlimited.
type TeamKeyLimits struct {
	Quota       *json.Number `json:"quota"`
	RateLimit5h *json.Number `json:"rate_limit_5h"`
	RateLimit1d *json.Number `json:"rate_limit_1d"`
	RateLimit7d *json.Number `json:"rate_limit_7d"`
}

func (l TeamKeyLimits) Apply(req *UpdateAPIKeyRequest) error {
	for _, pair := range []struct {
		n    *json.Number
		dest **float64
	}{
		{l.Quota, &req.Quota}, {l.RateLimit5h, &req.RateLimit5h}, {l.RateLimit1d, &req.RateLimit1d}, {l.RateLimit7d, &req.RateLimit7d},
	} {
		if pair.n == nil {
			continue
		}
		d, ok := parseTeamAmount(*pair.n)
		if !ok {
			return ErrTeamInvalidAmount
		}
		v := d.InexactFloat64()
		if !decimal.NewFromFloat(v).Equal(d) {
			return ErrTeamInvalidAmount
		}
		*pair.dest = &v
	}
	return nil
}

type TeamKeyUpdate struct {
	UpdateAPIKeyRequest
	Regenerate bool `json:"regenerate_key"`
}

func validTeamKeyName(name string) bool {
	return strings.TrimSpace(name) != "" && len(html.EscapeString(name)) <= 100
}

func NewTeamAPIKey(userID, teamID int64, req CreateAPIKeyRequest) (*APIKey, error) {
	if req.CustomKey != nil || !validTeamKeyName(req.Name) || req.ConcurrencyLimit < 0 || req.ConcurrencyLimit > math.MaxInt32 || (req.ExpiresInDays != nil && *req.ExpiresInDays > 36500) {
		return nil, ErrTeamInvalidInput
	}
	if err := validateCreateAPIKeyRequest(req); err != nil {
		return nil, err
	}
	if err := validateAPIKeyIPs(req.IPWhitelist, req.IPBlacklist); err != nil {
		return nil, err
	}
	ids, err := normalizeAPIKeyGroupIDs(req.GroupID, req.GroupIDs)
	if err != nil || len(ids) != 1 {
		return nil, ErrTeamInvalidInput
	}
	req.GroupID = &ids[0]
	k := newAPIKeyRecord(userID, "", ids, req)
	k.TeamID = &teamID
	return k, nil
}

func (u TeamKeyUpdate) Apply(k *APIKey) (APIKeyUpdateFields, error) {
	req := u.UpdateAPIKeyRequest
	if (req.Name != nil && !validTeamKeyName(*req.Name)) || (req.ConcurrencyLimit != nil && (*req.ConcurrencyLimit < 0 || *req.ConcurrencyLimit > math.MaxInt32)) ||
		(req.Status != nil && *req.Status != StatusActive && *req.Status != StatusAPIKeyDisabled && *req.Status != "inactive") {
		return APIKeyUpdateFields{}, ErrTeamInvalidInput
	}
	if req.GroupID != nil || req.GroupIDs != nil {
		var ids []int64
		if req.GroupIDs != nil {
			ids = *req.GroupIDs
		}
		normalized, err := normalizeAPIKeyGroupIDs(req.GroupID, ids)
		if err != nil || len(normalized) != 1 || k.GroupID == nil || normalized[0] != *k.GroupID {
			return APIKeyUpdateFields{}, ErrTeamInvalidInput
		}
	}
	if err := validateUpdateAPIKeyRequest(req); err != nil {
		return APIKeyUpdateFields{}, err
	}
	if err := validateAPIKeyIPUpdate(req); err != nil {
		return APIKeyUpdateFields{}, err
	}
	fields := applyAPIKeySettings(k, req)
	if fields.IsEmpty() && !u.Regenerate {
		return fields, ErrTeamInvalidInput
	}
	return fields, nil
}
