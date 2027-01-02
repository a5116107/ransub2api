//go:build unit

package repository

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRegionalConcurrencyRuntimeConfigRejectsUnsafeMembership(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"disabled-is-not-a-file", "{}", false},
		{"missing-member", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["b"],"LegacyRedisUser":"old"}`, false},
		{"duplicate-member", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["a","a"],"LegacyRedisUser":"old"}`, false},
		{"primary", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["a","b"],"LegacyRedisUser":"old"}`, true},
		{"regional-missing-region", `{"Mode":"regional","Instance":"a","Epoch":"one"}`, false},
		{"drain-wrong-role", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["a"],"LegacyRedisUser":"old","DrainAccountOperations":["issued-1"]}`, false},
		{"drain-duplicate", `{"Mode":"regional","Instance":"a","Epoch":"one","Region":"us","DrainAccountOperations":["id-1","id-1"]}`, false},
		{"drain-empty", `{"Mode":"regional","Instance":"a","Epoch":"one","Region":"us","DrainAccountOperations":[" "]}`, false},
		{"drain-original-ids", `{"Mode":"regional","Instance":"a","Epoch":"one","Region":"us","DrainAccountOperations":["id-1","id-2"]}`, true},
		{"legacy-video-peer", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["a"],"LegacyRedisUser":"old","VideoForward":{"Endpoint":"https://peer.example","PeerPin":"old-pin"}}`, false},
		{"explicit-video-peers", `{"Mode":"primary","Instance":"a","Epoch":"one","PrimaryInstances":["a"],"LegacyRedisUser":"old","VideoForward":{"Peers":[{"Authority":"regional:local:us","Endpoint":"https://us.example"},{"Authority":"regional:local:eu","Endpoint":"https://eu.example"}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runtime.json")
			require.NoError(t, os.WriteFile(path, []byte(tc.body), 0600))
			_, err := readRegionalConcurrencyConfig(path)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
