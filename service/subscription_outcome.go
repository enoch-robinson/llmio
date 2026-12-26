package service

import (
	"context"
	"time"

	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
)

// The Chat wire format can omit usage and cannot distinguish every Responses
// terminal event. Keep that information on the attempt, not in client bytes.
type subscriptionOutcome struct {
	incomplete string
	usage      *models.Usage
	failure    error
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
	}, func(input, output, total, cached int64) {
		if total == 0 {
			total = input + output
		}
		b.mu.Lock()
		b.subscription.usage = &models.Usage{
			PromptTokens: input, CompletionTokens: output, TotalTokens: total,
			PromptTokensDetails: models.PromptTokensDetails{CachedTokens: cached},
		}
		b.mu.Unlock()
	}, func(err error) {
		b.mu.Lock()
		b.subscription.failure = err
		b.mu.Unlock()
	})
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
}
