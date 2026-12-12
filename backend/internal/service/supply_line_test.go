//go:build unit

package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func supplyLineTestGroup(id int64, platform string, min, max *string, sources ...int64) Group {
	g := Group{ID: id, Platform: platform}
	switch {
	case sources != nil:
		g.ProcurementPolicy = &ProcurementPolicy{
			Version: 6, Revision: 1, MinRate: min, MaxRate: max,
			Sources: &domain.ProcurementSources{}, Buckets: &domain.ProcurementBuckets{},
			Quality: "not_required", Availability: "not_required",
			SourceGroupIDs: sources,
		}
	case min != nil || max != nil:
		g.ProcurementPolicy = &ProcurementPolicy{Version: 1, Revision: 1, MinRate: min, MaxRate: max}
	}
	return g
}

func strp(v string) *string { return &v }

func TestDeriveSupplyLinesGroupsByVendorAndInterval(t *testing.T) {
	lines := DeriveSupplyLines([]Group{
		supplyLineTestGroup(3, PlatformOpenAI, strp("0.05"), strp("0.10"), 9, 7),
		supplyLineTestGroup(1, PlatformOpenAI, strp("0.050"), strp("0.1"), 7),
		supplyLineTestGroup(2, PlatformOpenAI, strp("0.10"), strp("0.2")),
		supplyLineTestGroup(4, PlatformAnthropic, strp("0.05"), strp("0.1")),
	})
	require.Len(t, lines, 3)
	require.Equal(t, []int64{1, 3}, lines[0].ProductIDs)
	require.Equal(t, []int64{7, 9}, lines[0].SourceGroupIDs)
	require.False(t, lines[0].NoSources)
	require.Equal(t, "0.05", *lines[0].MinRate)
	require.Equal(t, "0.1", *lines[0].MaxRate)
	require.Equal(t, []int64{2}, lines[1].ProductIDs)
	require.True(t, lines[1].NoSources)
	require.Equal(t, PlatformAnthropic, lines[2].Platform)
}

func TestSupplyLineIntervalBoundaries(t *testing.T) {
	line := DeriveSupplyLines([]Group{supplyLineTestGroup(1, PlatformOpenAI, strp("0.05"), strp("0.1"))})[0]
	for rate, want := range map[float64]bool{0.0499: false, 0.05: true, 0.0999: true, 0.1: false} {
		got, err := line.ContainsRate(rate)
		require.NoError(t, err)
		require.Equal(t, want, got, rate)
	}
	_, err := line.ContainsRate(-1)
	require.Error(t, err)
}

func TestDeriveSupplyLinesUnboundedAndEmptySources(t *testing.T) {
	lines := DeriveSupplyLines([]Group{
		supplyLineTestGroup(1, PlatformOpenAI, nil, nil),
		supplyLineTestGroup(2, PlatformOpenAI, nil, nil),
	})
	require.Len(t, lines, 1)
	require.True(t, lines[0].Unbounded)
	require.True(t, lines[0].NoSources)
	require.Equal(t, []int64{1, 2}, lines[0].ProductIDs)
	ok, err := lines[0].ContainsRate(5)
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, DeriveSupplyLines(nil))
}

func TestDeriveSupplyLinesInvalidPolicyNeverAdmits(t *testing.T) {
	bad := Group{ID: 5, Platform: PlatformOpenAI, ProcurementPolicy: &ProcurementPolicy{
		Version: 1, Revision: 1, MinRate: strp("0.05"), SourceGroupIDs: []int64{7},
	}}
	lines := DeriveSupplyLines([]Group{bad})
	require.Len(t, lines, 1)
	require.True(t, lines[0].Invalid)
	require.True(t, lines[0].NoSources)
	ok, err := lines[0].ContainsRate(0.06)
	require.Error(t, err)
	require.False(t, ok)
}
