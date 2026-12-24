package service

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/tidwall/gjson"
)

type openAIEncryptedReasoningAffinityKey struct{}

type openAISessionBindingKey struct{}

// WithOpenAISessionBinding keeps history, fixed-source and cache-product affinity
// provisional until the complete response succeeds. Selection and slot
// admission share the original observation so a rejected route cannot pin the next
// request, nor can a slow completion overwrite a newer successful binding.
func (s *OpenAIGatewayService) WithOpenAISessionBinding(ctx context.Context, groupID *int64, sessionHash string) context.Context {
	if openAISessionBindingDeferred(ctx, groupID, sessionHash) {
		return ctx
	}
	if strings.TrimSpace(sessionHash) == "" || s == nil || s.cache == nil {
		return ctx
	}
	// A fixed group may refuse after selection or share a full key. Defer the
	// initial binding without granting any additional takeover rights.
	fixed := openAIFixedSourceGate(ctx)
	if (fixed == nil || groupID == nil || fixed.groupID != *groupID) &&
		ctx.Value(openAIEncryptedReasoningAffinityKey{}) != true && !procurementPreservesSession(ctx, groupID) {
		return ctx
	}
	accountID, err := s.getStickySessionAccountID(ctx, groupID, sessionHash)
	ctx = context.WithValue(ctx, openAISessionBindingKey{}, true)
	return withOpenAIStickyBindingSnapshot(ctx, groupID, sessionHash, accountID, err == nil || errors.Is(err, ErrStickySessionNotFound))
}

func openAISessionBindingDeferred(ctx context.Context, groupID *int64, sessionHash string) bool {
	return ctx.Value(openAISessionBindingKey{}) == true && openAIStickyBindingSnapshotFromContext(ctx, groupID, sessionHash) != nil
}

// BindOpenAISessionAfterSuccess is only called after a complete HTTP response
// or WS turn, never on admission, partial output, rejection or cancellation.
// Profit-control and compare-and-swap rules remain the binding authority.
func (s *OpenAIGatewayService) BindOpenAISessionAfterSuccess(ctx context.Context, groupID *int64, sessionHash string, accountID int64) error {
	if !openAISessionBindingDeferred(ctx, groupID, sessionHash) || ctx.Err() != nil {
		return nil
	}
	// Only an ordinary portable text turn may commit a cache-product takeover.
	// Opaque history, provider pointers and guardian ownership keep their native
	// contract even when the product also requires cache evidence.
	if procurementPreservesSession(ctx, groupID) && ctx.Value(openAIEncryptedReasoningAffinityKey{}) != true &&
		!openAIAgentRecoveryBound(ctx) && !preserveOpenAIGuardianParentBinding(ctx, sessionHash) {
		return s.BindStickySession(ctx, groupID, sessionHash, accountID)
	}
	return s.bindOpenAIStickySessionAfterAdmission(ctx, groupID, sessionHash, accountID)
}

// WithOpenAIEncryptedReasoningAffinity marks a Responses admission once, before
// account selection. It does not change hard admission or capacity decisions.
func WithOpenAIEncryptedReasoningAffinity(ctx context.Context, body []byte) context.Context {
	// Escaped keys may still contain the field, so retain the original lookup.
	if !bytes.Contains(body, []byte("encrypted_content")) && !bytes.Contains(body, []byte(`\u`)) {
		return context.WithValue(ctx, openAIEncryptedReasoningAffinityKey{}, false)
	}
	input := gjson.GetBytes(body, "input")
	found := false
	visit := func(item gjson.Result) {
		if item.Get("type").String() == "reasoning" {
			e := item.Get("encrypted_content")
			found = found || e.Type == gjson.String && e.String() != ""
		}
	}
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool { visit(item); return !found })
	} else if input.IsObject() {
		visit(input)
	}
	return context.WithValue(ctx, openAIEncryptedReasoningAffinityKey{}, found)
}
