package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGatewayCacheLiveCallIdentityAndController(t *testing.T) {
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	cache, ok := NewGatewayCache(client).(service.LiveCallStore)
	require.True(t, ok)
	otherInstance, ok := NewGatewayCache(client).(service.LiveCallStore)
	require.True(t, ok)
	record := &service.LiveCallRecord{
		CallID:                "call_secret",
		CallHash:              HashLiveCallID("call_secret"),
		AccountID:             11,
		APIKeyID:              22,
		UserID:                33,
		GroupID:               44,
		LeaseID:               "lease",
		MediaAuthority:        "regional:local:east",
		Model:                 "gpt-live-test",
		AttestationCiphertext: "encrypted-attestation",
		CreatedAt:             time.Now(),
		ExpiresAt:             time.Now().Add(time.Hour),
		Controller:            service.LiveControllerPending,
	}
	require.NoError(t, cache.SaveLiveCall(context.Background(), record, time.Hour))

	loaded, err := otherInstance.GetLiveCall(context.Background(), record.CallHash)
	require.NoError(t, err)
	require.Equal(t, record.CallID, loaded.CallID)
	require.Equal(t, record.AccountID, loaded.AccountID)
	require.Equal(t, record.MediaAuthority, loaded.MediaAuthority)
	require.Equal(t, record.AttestationCiphertext, loaded.AttestationCiphertext)

	claimed, err := cache.ClaimLiveController(context.Background(), record.CallHash, service.LiveControllerObserver, "observer-1")
	require.NoError(t, err)
	require.True(t, claimed)
	claimed, err = cache.ClaimLiveController(context.Background(), record.CallHash, service.LiveControllerProxy, "proxy-1")
	require.NoError(t, err)
	require.True(t, claimed)
	controller, owner, err := cache.GetLiveController(context.Background(), record.CallHash)
	require.NoError(t, err)
	require.Equal(t, service.LiveControllerProxy, controller)
	require.Equal(t, "proxy-1", owner)

	released, err := cache.ReleaseLiveController(context.Background(), record.CallHash, "proxy-1")
	require.NoError(t, err)
	require.True(t, released)
	closed, err := cache.MarkLiveCallClosed(context.Background(), record.CallHash, time.Hour)
	require.NoError(t, err)
	require.True(t, closed)
	closed, err = cache.MarkLiveCallClosed(context.Background(), record.CallHash, time.Hour)
	require.NoError(t, err)
	require.False(t, closed)

	fingerprint := config.UpstreamKeyFingerprint("live-cache-fixture")
	record.UpstreamKeyLease = &service.PersistentUpstreamKeyLease{Authority: "redis", Member: "live:fixture", Fingerprints: []string{fingerprint}, Resources: []service.PersistentUpstreamKeyResource{{Fingerprint: fingerprint}}}
	require.NoError(t, cache.SaveLiveCall(t.Context(), record, time.Hour))
	loaded, err = otherInstance.GetLiveCall(t.Context(), record.CallHash)
	require.NoError(t, err)
	require.Equal(t, record.UpstreamKeyLease, loaded.UpstreamKeyLease)
	liveLease := record.UpstreamKeyLease
	batchLease := *liveLease
	batchLease.Member = "batch:imgbatch_live_conflict:" + uuid.NewString()
	require.NoError(t, batchLease.Validate())
	record.UpstreamKeyLease = &batchLease
	require.ErrorIs(t, cache.SaveLiveCall(t.Context(), record, time.Hour), service.ErrUpstreamKeyPolicy,
		"a valid batch member must not become a Live call owner")
	encodedBatch, err := json.Marshal(batchLease)
	require.NoError(t, err)
	require.NoError(t, client.HSet(t.Context(), liveCallKey(record.CallHash), "upstream_key_lease", string(encodedBatch)).Err())
	_, err = otherInstance.GetLiveCall(t.Context(), record.CallHash)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy, "stored batch ownership must not authorize Live management")
	record.UpstreamKeyLease = liveLease
	require.NoError(t, client.HSet(t.Context(), liveCallKey(record.CallHash), "upstream_key_lease", "{").Err())
	_, err = otherInstance.GetLiveCall(t.Context(), record.CallHash)
	require.ErrorIs(t, err, service.ErrUpstreamKeyPolicy, "corrupt ownership must not become an unrestricted old call")
	record.UpstreamKeyLease = nil
	require.NoError(t, cache.SaveLiveCall(t.Context(), record, time.Hour))
	loaded, err = otherInstance.GetLiveCall(t.Context(), record.CallHash)
	require.NoError(t, err)
	require.Nil(t, loaded.UpstreamKeyLease, "legacy records remain readable without inheriting another ownership")
}
