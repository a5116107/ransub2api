package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Read only effective overrides from the same SQL snapshot as the route.
func accountGroupSelector(ctx context.Context, tx *sql.Tx, accountID int64) (int64, bool, error) {
	var account service.Account
	var credentials, extra []byte
	if err := tx.QueryRowContext(ctx, `SELECT platform,type,COALESCE(credentials,'{}'::jsonb),COALESCE(extra,'{}'::jsonb)
 FROM accounts WHERE id=$1 AND deleted_at IS NULL`, accountID).Scan(&account.Platform, &account.Type, &credentials, &extra); err != nil {
		return 0, false, err
	}
	if err := json.Unmarshal(credentials, &account.Credentials); err != nil {
		return 0, false, err
	}
	if err := json.Unmarshal(extra, &account.Extra); err != nil {
		return 0, false, err
	}
	if account.HasManagedOpenAIConnections() {
		return 0, false, nil // Native managed grants discard parent header overrides.
	}
	value, configured := account.GetHeaderOverrides()[strings.ToLower(service.APIKeyGroupHeader)]
	if !configured {
		return 0, false, nil
	}
	group, err := service.ParseAPIKeyRequestGroup(http.Header{service.APIKeyGroupHeader: {value}})
	if err != nil {
		return 0, true, nil // A dynamic/invalid selector is not a fixed route.
	}
	return group, true, nil
}

// Share the forwarding identity, not updated_at: usage, fault protection and
// manual concurrency may change while a valid model probe is running.
func accountRouteFingerprint(ctx context.Context, tx *sql.Tx, accountID int64, lock bool) ([32]byte, error) {
	return accountRouteFingerprintWithBinding(ctx, tx, accountID, lock, nil)
}

func accountRouteFingerprintWithBinding(ctx context.Context, tx *sql.Tx, accountID int64, lock bool, prepared *service.Account) ([32]byte, error) {
	seen := map[int64]bool{}
	accountLock, proxyLock := "", ""
	if lock {
		accountLock, proxyLock = " FOR UPDATE", " FOR SHARE"
	}
	var chain []byte
	for {
		if seen[accountID] {
			return [32]byte{}, fmt.Errorf("quality probe account parent cycle")
		}
		seen[accountID] = true
		account := &service.Account{}
		var credentials, extra []byte
		if err := tx.QueryRowContext(ctx, `SELECT platform,type,COALESCE(credentials,'{}'::jsonb),COALESCE(extra,'{}'::jsonb),proxy_id,parent_account_id
 FROM accounts WHERE id=$1 AND deleted_at IS NULL`+accountLock, accountID).Scan(
			&account.Platform, &account.Type, &credentials, &extra, &account.ProxyID, &account.ParentAccountID); err != nil {
			return [32]byte{}, err
		}
		if err := json.Unmarshal(credentials, &account.Credentials); err != nil {
			return [32]byte{}, err
		}
		if err := json.Unmarshal(extra, &account.Extra); err != nil {
			return [32]byte{}, err
		}
		if account.ProxyID != nil {
			account.Proxy = &service.Proxy{ID: *account.ProxyID}
			if err := tx.QueryRowContext(ctx, `SELECT protocol,host,port,COALESCE(username,''),COALESCE(password,'')
 FROM proxies WHERE id=$1 AND deleted_at IS NULL`+proxyLock, *account.ProxyID).Scan(
				&account.Proxy.Protocol, &account.Proxy.Host, &account.Proxy.Port, &account.Proxy.Username, &account.Proxy.Password); err != nil {
				return [32]byte{}, err
			}
		}
		fingerprint := service.AccountRouteFingerprint(account)
		if len(chain) == 0 && prepared != nil {
			preparedRoute, valid := service.AvailabilityPreparedRouteFingerprint(prepared)
			if prepared.ID != accountID || !valid || fingerprint != preparedRoute ||
				account.HasManagedOpenAIConnections() != (prepared.AuthConnectionID != "") {
				return [32]byte{}, service.ErrAvailabilityRouteChanged
			}
		}
		if len(chain) == 0 && account.ParentAccountID == nil {
			return fingerprint, nil
		}
		chain = append(chain, fingerprint[:]...)
		if account.ParentAccountID == nil {
			return sha256.Sum256(chain), nil
		}
		accountID = *account.ParentAccountID
	}
}
