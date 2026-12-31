package service

import (
	"context"
	"maps"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

type RequestStreamMode uint8

const (
	RequestStreamModeUnknown RequestStreamMode = iota
	RequestStreamModeStream
	RequestStreamModeNonStream
)

type requestStreamModeContextKey struct{}

func WithRequestStreamMode(ctx context.Context, mode RequestStreamMode) context.Context {
	return context.WithValue(ctx, requestStreamModeContextKey{}, mode)
}

func RequestStreamModeFromContext(ctx context.Context) RequestStreamMode {
	mode, _ := ctx.Value(requestStreamModeContextKey{}).(RequestStreamMode)
	return mode
}

func AccountEligibleForRequestStreamMode(account *Account, mode RequestStreamMode) bool {
	return account != nil && (mode != RequestStreamModeNonStream || !account.StreamOnly)
}

// A detail read may be newer than the scheduling bucket. Only this specific
// mismatch permits another selection; never turn an authority error into a retry.
type streamOnlyChanged int64

func (streamOnlyChanged) Error() string { return "account now requires streaming" }
func (streamOnlyChanged) Unwrap() error { return ErrNoAvailableAccounts }

// IsStreamOnlyChange distinguishes a revoked candidate from a busy slot.
func IsStreamOnlyChange(err error) bool {
	_, ok := err.(streamOnlyChanged)
	return ok
}

func selectWithStreamFallback[T any](ctx context.Context, excluded map[int64]struct{}, pick func(map[int64]struct{}) (*T, error)) (*T, error) {
	result, err := pick(excluded)
	if err == nil || RequestStreamModeFromContext(ctx) != RequestStreamModeNonStream {
		return result, err
	}
	var skipped map[int64]struct{}
	for {
		changed, ok := err.(streamOnlyChanged)
		if !ok {
			return result, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if skipped == nil {
			skipped = make(map[int64]struct{}, len(excluded)+1)
			maps.Copy(skipped, excluded)
		}
		id := int64(changed)
		if _, seen := skipped[id]; seen {
			return nil, ErrNoAvailableAccounts
		}
		skipped[id] = struct{}{}
		result, err = pick(skipped)
	}
}

// Without a profit gate no account refresh is otherwise required. Regional
// subscribers check their local snapshot at slot acquisition and again in
// ReadAccountAvailability immediately before sending. Publishers use the DB.
func checkUngatedStreamMode(ctx context.Context, repo AccountRepository, cfg *config.Config, selected *Account) error {
	if selected == nil || RequestStreamModeFromContext(ctx) != RequestStreamModeNonStream || (cfg != nil && cfg.Runtime.Role == config.RuntimeRoleGateway && cfg.Runtime.RegionalSchedulerFile != "") {
		return nil
	}
	reader, ok := repo.(accountRuntimeReader)
	if !ok {
		return nil
	}
	values, err := reader.AIOpsRuntime(ctx, []int64{selected.ID})
	value, found := values[selected.ID]
	if err != nil || !found {
		return denyOpenAITurn("latest_state_unavailable")
	}
	if value.StreamOnly {
		return denyOpenAITurn("account_ineligible")
	}
	return nil
}
