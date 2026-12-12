package domain

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func sourceGroupsTestPolicy(t *testing.T) *ProcurementPolicy {
	t.Helper()
	var policy ProcurementPolicy
	require.NoError(t, json.Unmarshal([]byte(`{"version":6,"revision":4,"min_rate":null,"max_rate":null,"sources":{"account_ids":null},"buckets":{"codes":null},"quality":"not_required","availability":"not_required","source_group_ids":[2,3]}`), &policy))
	return &policy
}

func TestProcurementSourceSnapshotAccountSourceGroups(t *testing.T) {
	policy := sourceGroupsTestPolicy(t)
	source := &ProcurementSourceSnapshot{Version: 1, ProductGroupID: 7, PolicyRevision: 4, GroupIDs: []int64{2, 3}, AccountIDs: []int64{10, 11},
		AccountSourceGroups: map[int64][]int64{10: {2, 3}, 11: {3}}}
	require.NoError(t, source.ValidateFor(7, policy))

	// Missing map stays valid: same-source ordering is simply unavailable.
	legacy := source.Clone()
	legacy.AccountSourceGroups = nil
	require.NoError(t, legacy.ValidateFor(7, policy))

	for name, mutate := range map[string]func(*ProcurementSourceSnapshot){
		"unknown account":  func(s *ProcurementSourceSnapshot) { s.AccountSourceGroups[12] = []int64{2} },
		"empty groups":     func(s *ProcurementSourceSnapshot) { s.AccountSourceGroups[10] = []int64{} },
		"foreign group":    func(s *ProcurementSourceSnapshot) { s.AccountSourceGroups[10] = []int64{2, 9} },
		"unsorted groups":  func(s *ProcurementSourceSnapshot) { s.AccountSourceGroups[10] = []int64{3, 2} },
		"duplicate groups": func(s *ProcurementSourceSnapshot) { s.AccountSourceGroups[10] = []int64{2, 2} },
	} {
		broken := source.Clone()
		mutate(broken)
		require.Error(t, broken.ValidateFor(7, policy), name)
	}

	// Clone is deep.
	copy := source.Clone()
	copy.AccountSourceGroups[10][0] = 99
	delete(copy.AccountSourceGroups, 11)
	require.Equal(t, []int64{2, 3}, source.AccountSourceGroups[10])
	require.Equal(t, []int64{3}, source.AccountSourceGroups[11])

	// Never serialized: regional JSON contract unchanged and still decodes.
	encoded, err := json.Marshal(source)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "source_groups")
	var decoded ProcurementSourceSnapshot
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Nil(t, decoded.AccountSourceGroups)
	require.NoError(t, decoded.ValidateFor(7, policy))
}
