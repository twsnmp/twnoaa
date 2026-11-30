package ai

import (
	"context"
	"errors"
	"testing"
	"time"

	"twnoaa/pkg/ai/gemini"
)

func TestClassifyRetryableError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		retryable   bool
		isRateLimit bool
		retryAfter  time.Duration
	}{
		{
			name: "nil error",
			err:  nil,
		},
		{
			name: "context canceled",
			err:  context.Canceled,
		},
		{
			name: "gemini 429",
			err: &gemini.APIError{
				HTTPStatus: 429,
				Status:     "RESOURCE_EXHAUSTED",
				Message:    "Quota exceeded",
				RetryAfter: 15 * time.Second,
			},
			retryable:   true,
			isRateLimit: true,
			retryAfter:  15 * time.Second,
		},
		{
			name: "gemini 503",
			err: &gemini.APIError{
				HTTPStatus: 503,
				Status:     "UNAVAILABLE",
				Message:    "overloaded",
			},
			retryable:   true,
			isRateLimit: false,
		},
		{
			name: "gemini 400 non-retryable",
			err: &gemini.APIError{
				HTTPStatus: 400,
				Status:     "INVALID_ARGUMENT",
				Message:    "bad request",
			},
			retryable: false,
		},
		{
			name:        "generic 429 string",
			err:         errors.New("openrouter HTTP 429 Too Many Requests"),
			retryable:   true,
			isRateLimit: true,
		},
		{
			name:      "generic 502 string",
			err:       errors.New("502 Bad Gateway"),
			retryable: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			retryable, isRL, retryAfter := ClassifyRetryableError(tc.err)
			if retryable != tc.retryable || isRL != tc.isRateLimit || retryAfter != tc.retryAfter {
				t.Fatalf("got (%v, %v, %v), want (%v, %v, %v)",
					retryable, isRL, retryAfter, tc.retryable, tc.isRateLimit, tc.retryAfter)
			}
		})
	}
}

func TestComputeRetryDelay(t *testing.T) {
	d0 := ComputeRetryDelay(0, 0, 5*time.Second, 60*time.Second)
	if d0 != 5*time.Second {
		t.Fatalf("attempt 0: got %v, want 5s", d0)
	}
	d1 := ComputeRetryDelay(1, 0, 5*time.Second, 60*time.Second)
	if d1 != 10*time.Second {
		t.Fatalf("attempt 1: got %v, want 10s", d1)
	}
	dCap := ComputeRetryDelay(10, 0, 5*time.Second, 60*time.Second)
	if dCap != 60*time.Second {
		t.Fatalf("cap: got %v, want 60s", dCap)
	}
	dSuggested := ComputeRetryDelay(0, 20*time.Second, 5*time.Second, 60*time.Second)
	if dSuggested != 20*time.Second+500*time.Millisecond {
		t.Fatalf("suggested: got %v, want 20.5s", dSuggested)
	}
}

func TestNextAdaptivePacing(t *testing.T) {
	p1 := NextAdaptivePacing(2*time.Second, 12*time.Second)
	if p1 != 4*time.Second {
		t.Fatalf("got %v, want 4s", p1)
	}
	p2 := NextAdaptivePacing(p1, 12*time.Second)
	if p2 != 8*time.Second {
		t.Fatalf("got %v, want 8s", p2)
	}
	p3 := NextAdaptivePacing(p2, 12*time.Second)
	if p3 != 12*time.Second {
		t.Fatalf("got %v, want 12s", p3)
	}
}
