package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"twnoaa/pkg/ai"
	"twnoaa/pkg/ai/gemini"
	"twnoaa/pkg/datastore"
)

func TestRunBatchScanAnalysis_RetryAndAdaptivePacing(t *testing.T) {
	store, err := datastore.NewStorePath(t.TempDir())
	if err != nil {
		t.Fatalf("NewStorePath: %v", err)
	}
	defer store.Close()

	sig1 := &datastore.ScanSignal{ID: "sig-1", FreqHz: 145825000}
	sig2 := &datastore.ScanSignal{ID: "sig-2", FreqHz: 433920000}
	if err := store.UpsertScanSignal(sig1); err != nil {
		t.Fatalf("UpsertScanSignal sig1: %v", err)
	}
	if err := store.UpsertScanSignal(sig2); err != nil {
		t.Fatalf("UpsertScanSignal sig2: %v", err)
	}

	app := &App{store: store}

	attempts := map[string]int{}
	var sleeps []time.Duration
	var progressEvents []map[string]interface{}

	succeeded, failed, lastErr := app.runBatchScanAnalysis(
		context.Background(),
		[]string{"sig-1", "sig-2"},
		2*time.Second,
		3,
		1*time.Second,
		10*time.Second,
		func(_ context.Context, sig *datastore.ScanSignal) (*ai.ScanAnalysisResult, error) {
			attempts[sig.ID]++
			if sig.ID == "sig-1" && attempts[sig.ID] <= 2 {
				return nil, &gemini.APIError{
					HTTPStatus: 429,
					Status:     "RESOURCE_EXHAUSTED",
					Message:    "Rate limit exceeded",
				}
			}
			return &ai.ScanAnalysisResult{
				Status:     "known",
				Label:      "Test Signal",
				Confidence: "high",
				AnalysisMD: "OK",
			}, nil
		},
		func(_ context.Context, d time.Duration) bool {
			sleeps = append(sleeps, d)
			return true
		},
		func(p map[string]interface{}) {
			progressEvents = append(progressEvents, p)
		},
		nil,
	)

	if succeeded != 2 || failed != 0 || lastErr != "" {
		t.Fatalf("unexpected counts: succeeded=%d failed=%d lastErr=%q", succeeded, failed, lastErr)
	}
	if attempts["sig-1"] != 3 || attempts["sig-2"] != 1 {
		t.Fatalf("unexpected attempts: %+v", attempts)
	}
	// sig-1 retries twice (1s, 2s) and bumps pacing from 2s -> 4s -> 8s before sig-2.
	if len(sleeps) != 3 || sleeps[0] != 1*time.Second || sleeps[1] != 2*time.Second || sleeps[2] != 8*time.Second {
		t.Fatalf("unexpected sleep durations: %v", sleeps)
	}
	if len(progressEvents) == 0 || progressEvents[len(progressEvents)-1]["done"] != true {
		t.Fatalf("expected final done=true event, got %+v", progressEvents)
	}

	got1, ok := store.GetScanSignal("sig-1")
	if !ok || !got1.AIAnalyzed || got1.AILabel != "Test Signal" {
		t.Fatalf("sig-1 not persisted as analyzed: %+v (ok=%v)", got1, ok)
	}
}

func TestRunBatchScanAnalysis_NonRetryableAndExhausted(t *testing.T) {
	store, err := datastore.NewStorePath(t.TempDir())
	if err != nil {
		t.Fatalf("NewStorePath: %v", err)
	}
	defer store.Close()

	if err := store.UpsertScanSignal(&datastore.ScanSignal{ID: "sig-bad", FreqHz: 100000000}); err != nil {
		t.Fatalf("UpsertScanSignal: %v", err)
	}

	app := &App{store: store}
	calls := 0
	succeeded, failed, lastErr := app.runBatchScanAnalysis(
		context.Background(),
		[]string{"sig-bad"},
		0,
		2,
		1*time.Second,
		5*time.Second,
		func(_ context.Context, _ *datastore.ScanSignal) (*ai.ScanAnalysisResult, error) {
			calls++
			return nil, errors.New("429 Too Many Requests")
		},
		func(_ context.Context, _ time.Duration) bool { return true },
		nil,
		nil,
	)

	if succeeded != 0 || failed != 1 || lastErr == "" {
		t.Fatalf("expected 0 succeeded, 1 failed; got %d, %d, %q", succeeded, failed, lastErr)
	}
	if calls != 3 {
		t.Fatalf("expected 1 initial + 2 retries = 3 calls, got %d", calls)
	}
}
