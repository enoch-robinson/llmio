package service

import (
	"context"
	"time"

	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/models"
)

// The Chat wire format can omit usage and cannot distinguish every Responses
// terminal event. Keep that information on the attempt, not in client bytes.
type subscriptionOutcome struct {
	incomplete string
	usage      *models.Usage
	cache      *models.CacheDiagnostic
	failure    error
	requested  string
	actual     string
	fallback   bool
}

// Keep the initial request tier for the whole attempt, including a possible
// one-shot standard retry. The wire response alone cannot identify that retry.
func (b *BridgeNotes) tierContext(ctx context.Context, tier string, fallback bool) context.Context {
	if b == nil {
		return chatgpt.WithTier(ctx, tier, fallback, nil)
	}
	b.mu.Lock()
	if !fallback {
		b.subscription.requested = tier
	}
	b.subscription.fallback = fallback
	b.subscription.cache = nil
	b.mu.Unlock()
	return chatgpt.WithTier(ctx, tier, fallback, func(actual string) {
		b.mu.Lock()
		b.subscription.actual = actual
		b.mu.Unlock()
	})
}

// Append only fixed codes, including in protected logs. Never infer a served
// tier from latency, a model alias, or a missing upstream field.
func (s subscriptionOutcome) tierNotes(notes string) string {
	if s.requested == "" {
		return notes
	}
	if notes != "" {
		notes += ","
	}
	if s.requested == "fast" {
		notes += "tier_request_fast"
	} else {
		notes += "tier_request_default"
	}
	switch s.actual {
	case "fast":
		notes += ",tier_actual_fast"
	case "default":
		notes += ",tier_actual_default"
	default:
		notes += ",tier_actual_unknown"
	}
	if s.fallback {
		notes += ",tier_fallback"
	} else if s.requested == "fast" && s.actual == "default" {
		notes += ",tier_downgraded"
	}
	return notes
}

func subscriptionUsage(u planbridge.AggregateUsage) models.Usage {
	return models.Usage{
		PromptTokens: u.InputTokens, CompletionTokens: u.OutputTokens, TotalTokens: u.TotalTokens,
		PromptTokensDetails: models.PromptTokensDetails{
			CachedTokens: u.CachedTokens, CacheUnreported: u.CacheUnreported,
			CacheWriteTokens: u.CacheWriteTokens, CacheWriteTokensDetails: u.CacheWriteTokensDetails,
		},
	}
}

func (b *BridgeNotes) subscriptionContext(ctx context.Context, includeUsage bool) context.Context {
	if b == nil {
		b = NewBridgeNotes()
	}
	return chatgpt.WithResponseOptions(ctx, includeUsage, func(reason string) {
		switch reason {
		case "max_output_tokens", "content_filter":
		default:
			reason = "unknown"
		}
		b.mu.Lock()
		b.subscription.incomplete = reason
		b.mu.Unlock()
	}, func(u planbridge.AggregateUsage) {
		b.mu.Lock()
		b.subscription.usage = new(subscriptionUsage(u))
		b.mu.Unlock()
	}, func(err error) {
		b.mu.Lock()
		b.subscription.failure = err
		b.mu.Unlock()
	})
}

func (b *BridgeNotes) recordCache(d models.CacheDiagnostic) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subscription.cache = &d
}

func (b *BridgeNotes) subscriptionResult() subscriptionOutcome {
	if b == nil {
		return subscriptionOutcome{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subscription
}

func (s subscriptionOutcome) meter(log *models.ChatLog, start time.Time) {
	if s.usage != nil {
		log.Usage = *s.usage
		log.Tps = float64(log.CompletionTokens) / time.Since(start).Seconds()
	}
	if s.cache != nil {
		log.PromptTokensDetails.CacheDiagnostic = s.cache
	}
}
