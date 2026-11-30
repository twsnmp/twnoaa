package ai

import (
	"context"
	"errors"
	"strings"
	"time"

	"twnoaa/pkg/ai/gemini"
)

const (
	// DefaultBatchMaxRetries is the maximum number of retry attempts per signal in batch AI analysis.
	DefaultBatchMaxRetries = 4
	// DefaultBatchInitialBackoff is the base wait before retrying a rate-limited or transient AI error.
	DefaultBatchInitialBackoff = 5 * time.Second
	// DefaultBatchMaxBackoff caps exponential backoff wait durations.
	DefaultBatchMaxBackoff = 60 * time.Second
	// DefaultBatchMaxRetryAfter caps server-specified Retry-After waits.
	DefaultBatchMaxRetryAfter = 90 * time.Second
	// DefaultBatchMaxPacing caps adaptive inter-request pacing in a batch.
	DefaultBatchMaxPacing = 12 * time.Second
)

// DefaultBatchPacing returns a conservative initial inter-request delay for batch AI calls.
// Local providers like Ollama require no pacing, while cloud APIs (especially free tiers)
// benefit from a brief pause to reduce 429 rate-limit bursts.
func DefaultBatchPacing(provider string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "ollama":
		return 0
	case "gemini", "openrouter", "openai", "anthropic":
		return 2 * time.Second
	default:
		return 1 * time.Second
	}
}

// ClassifyRetryableError reports whether err is transient/rate-limited and safe to retry,
// whether it specifically represents a rate limit, and any server-suggested retry delay.
func ClassifyRetryableError(err error) (retryable bool, isRateLimit bool, retryAfter time.Duration) {
	if err == nil {
		return false, false, 0
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, false, 0
	}

	var gErr *gemini.APIError
	if errors.As(err, &gErr) {
		if gErr.IsRateLimit() {
			return true, true, gErr.RetryAfter
		}
		if gErr.HTTPStatus >= 500 && gErr.HTTPStatus < 600 || strings.EqualFold(gErr.Status, "UNAVAILABLE") {
			return true, false, gErr.RetryAfter
		}
		return false, false, 0
	}

	msg := strings.ToLower(err.Error())
	rateLimitPatterns := []string{
		"429",
		"too many requests",
		"rate limit",
		"rate_limit",
		"resource_exhausted",
		"requests per minute",
		"quota exceeded",
	}
	for _, p := range rateLimitPatterns {
		if strings.Contains(msg, p) {
			return true, true, 0
		}
	}

	transientPatterns := []string{
		"502",
		"503",
		"504",
		"service unavailable",
		"overloaded",
		"temporarily unavailable",
		"bad gateway",
		"gateway timeout",
	}
	for _, p := range transientPatterns {
		if strings.Contains(msg, p) {
			return true, false, 0
		}
	}

	return false, false, 0
}

// ComputeRetryDelay calculates the wait duration before retry attempt (0-indexed),
// honoring server-provided retryAfter when larger than the exponential backoff.
func ComputeRetryDelay(attempt int, retryAfter, initial, maxBackoff time.Duration) time.Duration {
	if initial <= 0 {
		initial = DefaultBatchInitialBackoff
	}
	if maxBackoff <= 0 {
		maxBackoff = DefaultBatchMaxBackoff
	}
	if attempt < 0 {
		attempt = 0
	}

	delay := initial
	for i := 0; i < attempt; i++ {
		if delay >= maxBackoff/2 {
			delay = maxBackoff
			break
		}
		delay *= 2
	}
	if delay > maxBackoff {
		delay = maxBackoff
	}

	if retryAfter > 0 {
		suggested := retryAfter + 500*time.Millisecond
		if suggested > DefaultBatchMaxRetryAfter {
			suggested = DefaultBatchMaxRetryAfter
		}
		if suggested > delay {
			delay = suggested
		}
	}

	return delay
}

// NextAdaptivePacing increases the inter-request pacing delay after a rate-limit error.
func NextAdaptivePacing(current, maxPacing time.Duration) time.Duration {
	if maxPacing <= 0 {
		maxPacing = DefaultBatchMaxPacing
	}
	if current < 4*time.Second {
		if 4*time.Second > maxPacing {
			return maxPacing
		}
		return 4 * time.Second
	}
	next := current * 2
	if next > maxPacing {
		return maxPacing
	}
	return next
}
