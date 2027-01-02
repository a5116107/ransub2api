package service

import "testing"

func TestAccountEligibleForRequestStreamMode(t *testing.T) {
	tests := []struct {
		name       string
		streamOnly bool
		mode       RequestStreamMode
		want       bool
	}{
		{name: "stream-only stream", streamOnly: true, mode: RequestStreamModeStream, want: true},
		{name: "stream-only non-stream", streamOnly: true, mode: RequestStreamModeNonStream, want: false},
		{name: "stream-only unknown", streamOnly: true, mode: RequestStreamModeUnknown, want: true},
		{name: "ordinary non-stream", mode: RequestStreamModeNonStream, want: true},
		{name: "ordinary stream", mode: RequestStreamModeStream, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			account := &Account{StreamOnly: test.streamOnly}
			if got := AccountEligibleForRequestStreamMode(account, test.mode); got != test.want {
				t.Fatalf("eligible = %v, want %v", got, test.want)
			}
		})
	}
}

func TestStreamOnlySharedCandidates(t *testing.T) {
	accounts := []Account{{ID: 1, StreamOnly: true}, {ID: 2}}
	filtered := filterAPIKeyGroupAccounts(WithRequestStreamMode(t.Context(), RequestStreamModeNonStream), accounts)
	if len(filtered) != 1 || filtered[0].ID != 2 {
		t.Fatal("non-stream should keep only the ordinary account")
	}
	if got := filterAPIKeyGroupAccounts(WithRequestStreamMode(t.Context(), RequestStreamModeStream), accounts); len(got) != 2 || got[0].ID != 1 {
		t.Fatal("filtering mutated the shared scheduler slice")
	}
}
