package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"twnoaa/pkg/ai"
	"twnoaa/pkg/datastore"
	"twnoaa/pkg/logger"
	"twnoaa/pkg/scanner"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func (a *App) startIdleScannerScheduler() {
	if a.scanner == nil {
		return
	}

	a.scanner.SetCallbacks(
		func(st scanner.Status) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "scan_status", st)
			}
		},
		func(sig *datastore.ScanSignal) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "scan_signal", sig)
			}
		},
	)

	logger.Infof("SCANNER", "Idle spectrum scanner scheduler started (interval=15s)")
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-a.ctx.Done():
			a.stopScannerIfRunning("Application shutting down")
			return
		case <-ticker.C:
			cfg := a.store.GetConfig()
			if !cfg.AutoScan {
				continue
			}

			a.recMu.Lock()
			isRec := a.recording
			a.recMu.Unlock()
			if isRec {
				continue
			}

			a.scanMu.Lock()
			isManual := a.manualMonitor
			isScanning := a.scanning
			a.scanMu.Unlock()
			a.decoderMu.Lock()
			isDecoding := a.decoderActive
			paused := a.pausedDecoder
			a.decoderMu.Unlock()
			if isManual || isScanning || isDecoding {
				continue
			}

			preemptMin := cfg.ScanPreemptMinutes
			if preemptMin <= 0 {
				preemptMin = 4
			}
			if soon, reason := a.isRecordablePassImminent(cfg, time.Duration(preemptMin)*time.Minute); soon {
				logger.Debugf("SCANNER", "Deferring idle scan: %s", reason)
				continue
			}

			// Priority 2: Auto-resume a decoder paused by a satellite pass (AOS preemption)
			if paused != nil {
				logger.Infof("DECODER", "Auto-resuming paused decoder %s at %.3f MHz after satellite pass", paused.decoderID, float64(paused.freqHz)/1e6)
				a.decoderMu.Lock()
				a.pausedDecoder = nil
				a.decoderMu.Unlock()
				_ = a.startDecoderInternal(paused.decoderID, paused.freqHz, false)
				continue
			}

			_ = a.startScanInternal(false)
		}
	}
}

func (a *App) isRecordablePassImminent(cfg datastore.Config, margin time.Duration) (bool, string) {
	if !cfg.AutoRecord || a.tracker == nil {
		return false, ""
	}
	passes, err := a.tracker.GetUpcomingPasses(cfg.ObserverLat, cfg.ObserverLon, cfg.ObserverAlt, 2)
	if err != nil {
		return false, ""
	}
	now := time.Now()
	for _, p := range passes {
		if cfg.BiasTee && p.Frequency > 140000000 {
			continue
		}
		if !isSatMatchISSRecordMode(p.SatName, cfg.ISSRecordMode) {
			continue
		}
		if p.LOS.Before(now) {
			continue
		}
		untilAOS := p.AOS.Sub(now)
		if untilAOS <= margin {
			return true, fmt.Sprintf("%s AOS in %ds", p.SatName, int(untilAOS.Seconds()))
		}
	}
	return false, ""
}

func (a *App) startScanInternal(baselineMode bool) error {
	a.recMu.Lock()
	isRec := a.recording
	a.recMu.Unlock()
	if isRec {
		return fmt.Errorf("satellite recording is in progress")
	}

	a.decoderMu.Lock()
	isDecoding := a.decoderActive
	a.decoderMu.Unlock()
	if isDecoding {
		return fmt.Errorf("decoder capture is active (Priority 2) — stop decoder before scanning")
	}

	a.scanMu.Lock()
	if a.manualMonitor {
		a.scanMu.Unlock()
		return fmt.Errorf("manual SDR monitor is active")
	}
	if a.scanning {
		a.scanMu.Unlock()
		return fmt.Errorf("spectrum scan is already running")
	}

	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	scanCtx, cancel := context.WithCancel(baseCtx)
	a.scanning = true
	a.scanCancel = cancel
	a.scanMu.Unlock()

	cfg := a.store.GetConfig()

	// Background preemption monitor while scanning
	preemptReasonCh := make(chan string, 1)
	go func() {
		monTicker := time.NewTicker(5 * time.Second)
		defer monTicker.Stop()
		preemptMin := cfg.ScanPreemptMinutes
		if preemptMin <= 0 {
			preemptMin = 4
		}
		margin := time.Duration(preemptMin) * time.Minute

		for {
			select {
			case <-scanCtx.Done():
				return
			case <-monTicker.C:
				curCfg := a.store.GetConfig()
				if soon, reason := a.isRecordablePassImminent(curCfg, margin); soon {
					select {
					case preemptReasonCh <- reason:
					default:
					}
					logger.Infof("SCANNER", "Preempting scan for upcoming satellite pass: %s", reason)
					cancel()
					return
				}
			}
		}
	}()

	go func() {
		defer func() {
			cancel()
			a.scanMu.Lock()
			a.scanning = false
			a.scanCancel = nil
			a.scanMu.Unlock()
		}()

		err := a.scanner.RunScan(scanCtx, cfg, baselineMode, "Upcoming satellite pass")
		if err != nil && err != context.Canceled {
			logger.Warnf("SCANNER", "Scan finished with error: %v", err)
		}
	}()

	return nil
}

func (a *App) stopScannerIfRunning(reason string) {
	a.scanMu.Lock()
	isScanning := a.scanning
	cancel := a.scanCancel
	a.scanMu.Unlock()

	if !isScanning || cancel == nil {
		return
	}

	logger.Infof("SCANNER", "Stopping active scan (%s)", reason)
	cancel()

	// Wait briefly for the scanner goroutine to release the RTL-SDR device
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.scanMu.Lock()
		stillRunning := a.scanning
		a.scanMu.Unlock()
		if !stillRunning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// --- Wails Frontend Bindings for Spectrum Scanner ---

func (a *App) GetScanSignals() []*datastore.ScanSignal {
	if a.store == nil {
		return []*datastore.ScanSignal{}
	}
	cfg := a.store.GetConfig()
	signals := a.store.GetScanSignals()
	for _, sig := range signals {
		m := ai.LookupBand(sig.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
		sig.BandAllocation = m.AllocationJA
		sig.BandAllocationEN = m.AllocationEN
		sig.BandCategory = m.Category
		sig.BandRegion = m.Region
	}
	return signals
}

func (a *App) GetScannerStatus() scanner.Status {
	if a.scanner == nil {
		return scanner.Status{State: "idle"}
	}
	return a.scanner.GetStatus()
}

func (a *App) GetScanBaseline() []datastore.BaselineEntry {
	if a.store == nil {
		return []datastore.BaselineEntry{}
	}
	return a.store.GetScanBaseline()
}

func (a *App) StartManualScan(baselineMode bool) string {
	if err := a.startScanInternal(baselineMode); err != nil {
		return fmt.Sprintf("Failed to start scan: %v", err)
	}
	if baselineMode {
		return "Baseline calibration started"
	}
	return "Spectrum scan started"
}

func (a *App) StopManualScan() string {
	a.stopScannerIfRunning("Stopped by user")
	return "Spectrum scan stopped"
}

func (a *App) DeleteScanSignals(ids []string) string {
	if a.store == nil || len(ids) == 0 {
		return "No signals selected"
	}
	for _, id := range ids {
		if sig, ok := a.store.GetScanSignal(id); ok && sig.SpectrogramPath != "" {
			_ = os.Remove(sig.SpectrogramPath)
		}
	}
	if err := a.store.DeleteScanSignals(ids); err != nil {
		return fmt.Sprintf("Error deleting signals: %v", err)
	}
	return fmt.Sprintf("Deleted %d signals", len(ids))
}

func (a *App) ClearScanSignals() string {
	if a.store == nil {
		return "Datastore not initialized"
	}
	for _, sig := range a.store.GetScanSignals() {
		if sig.SpectrogramPath != "" {
			_ = os.Remove(sig.SpectrogramPath)
		}
	}
	if err := a.store.ClearScanSignals(); err != nil {
		return fmt.Sprintf("Error clearing signals: %v", err)
	}
	return "All scan signals cleared"
}

func (a *App) RequestSignalReobserve(id string) string {
	if a.store == nil {
		return "Datastore not initialized"
	}
	sig, ok := a.store.GetScanSignal(id)
	if !ok {
		return "Signal not found"
	}
	sig.PendingReobserve = true
	if err := a.store.UpsertScanSignal(sig); err != nil {
		return fmt.Sprintf("Error queuing re-observation: %v", err)
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "scan_signal", sig)
	}
	return "Queued for next idle scan"
}

func (a *App) BatchAnalyzeScanSignals(ids []string, lang string) string {
	if a.store == nil || len(ids) == 0 {
		return "No signals selected"
	}

	a.scanAIMu.Lock()
	if a.scanAIRunning {
		a.scanAIMu.Unlock()
		return "Batch AI analysis is already running"
	}
	a.scanAIRunning = true
	a.scanAIMu.Unlock()

	go func() {
		defer func() {
			a.scanAIMu.Lock()
			a.scanAIRunning = false
			a.scanAIMu.Unlock()
		}()

		cfg := a.store.GetConfig()
		ctx := a.ctx
		if ctx == nil {
			ctx = context.Background()
		}

		emitProgress := func(payload map[string]interface{}) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "scan_ai_progress", payload)
			}
		}
		emitSignal := func(sig *datastore.ScanSignal) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "scan_signal", sig)
			}
		}

		a.runBatchScanAnalysis(
			ctx,
			ids,
			ai.DefaultBatchPacing(cfg.ActiveProvider),
			ai.DefaultBatchMaxRetries,
			ai.DefaultBatchInitialBackoff,
			ai.DefaultBatchMaxBackoff,
			func(callCtx context.Context, sig *datastore.ScanSignal) (*ai.ScanAnalysisResult, error) {
				return ai.AnalyzeScanSignal(callCtx, cfg, sig, lang)
			},
			sleepWithContext,
			emitProgress,
			emitSignal,
		)
	}()

	return fmt.Sprintf("Started batch AI analysis for %d signals", len(ids))
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *App) runBatchScanAnalysis(
	ctx context.Context,
	ids []string,
	initialPacing time.Duration,
	maxRetries int,
	initialBackoff time.Duration,
	maxBackoff time.Duration,
	analyzeFn func(context.Context, *datastore.ScanSignal) (*ai.ScanAnalysisResult, error),
	sleepFn func(context.Context, time.Duration) bool,
	emitProgress func(map[string]interface{}),
	emitSignal func(*datastore.ScanSignal),
) (succeeded int, failed int, lastErr string) {
	total := len(ids)
	pacing := initialPacing

	for i, id := range ids {
		if ctx.Err() != nil {
			break
		}

		if i > 0 && pacing > 0 {
			if !sleepFn(ctx, pacing) {
				break
			}
		}

		sig, ok := a.store.GetScanSignal(id)
		if !ok {
			continue
		}

		if emitProgress != nil {
			emitProgress(map[string]interface{}{
				"total":        total,
				"current":      i + 1,
				"current_freq": sig.FreqHz,
				"done":         false,
				"succeeded":    succeeded,
				"failed":       failed,
			})
		}

		var res *ai.ScanAnalysisResult
		var err error
		for attempt := 0; attempt <= maxRetries; attempt++ {
			res, err = analyzeFn(ctx, sig)
			if err == nil {
				break
			}

			retryable, isRateLimit, retryAfter := ai.ClassifyRetryableError(err)
			if !retryable || attempt >= maxRetries {
				break
			}

			if isRateLimit {
				pacing = ai.NextAdaptivePacing(pacing, ai.DefaultBatchMaxPacing)
			}

			wait := ai.ComputeRetryDelay(attempt, retryAfter, initialBackoff, maxBackoff)
			logger.Warnf("SCANNER", "AI analysis retry %d/%d for %.4f MHz in %v (pacing=%v): %v",
				attempt+1, maxRetries, float64(sig.FreqHz)/1e6, wait, pacing, err)

			if emitProgress != nil {
				emitProgress(map[string]interface{}{
					"total":          total,
					"current":        i + 1,
					"current_freq":   sig.FreqHz,
					"done":           false,
					"retrying":       true,
					"retry_attempt":  attempt + 1,
					"max_retries":    maxRetries,
					"retry_wait_sec": int(wait.Round(time.Second).Seconds()),
					"error":          err.Error(),
					"succeeded":      succeeded,
					"failed":         failed,
				})
			}

			if !sleepFn(ctx, wait) {
				err = ctx.Err()
				break
			}
		}

		if err != nil {
			failed++
			lastErr = err.Error()
			logger.Errorf("SCANNER", "AI analysis failed for %.4f MHz: %v", float64(sig.FreqHz)/1e6, err)
			if emitProgress != nil {
				emitProgress(map[string]interface{}{
					"total":        total,
					"current":      i + 1,
					"current_freq": sig.FreqHz,
					"done":         false,
					"error":        err.Error(),
					"succeeded":    succeeded,
					"failed":       failed,
				})
			}
			continue
		}

		sig.AIAnalyzed = true
		sig.AIStatus = res.Status
		sig.AILabel = res.Label
		sig.AIConfidence = res.Confidence
		sig.AIAnalysis = res.AnalysisMD
		sig.AIAnalysisDate = time.Now()
		sig.ClassificationSrc = "llm"
		sig.NeedsLLM = false
		_ = a.store.UpsertScanSignal(sig)
		succeeded++

		if emitSignal != nil {
			emitSignal(sig)
		}
	}

	if emitProgress != nil {
		emitProgress(map[string]interface{}{
			"total":      total,
			"current":    total,
			"done":       true,
			"succeeded":  succeeded,
			"failed":     failed,
			"last_error": lastErr,
		})
	}
	return succeeded, failed, lastErr
}

// SetScanSignalStatus allows manually overriding a signal's classification ("known", "unknown", or "noise").
func (a *App) SetScanSignalStatus(id string, status string) string {
	if a.store == nil {
		return "Datastore not initialized"
	}
	switch status {
	case "known", "unknown", "noise":
	default:
		return fmt.Sprintf("Invalid status: %s", status)
	}
	sig, ok := a.store.GetScanSignal(id)
	if !ok {
		return "Signal not found"
	}
	sig.AIAnalyzed = true
	sig.AIStatus = status
	sig.ClassificationSrc = "manual"
	sig.NeedsLLM = false
	if sig.AIConfidence == "" {
		sig.AIConfidence = "high"
	}
	if sig.AILabel == "" {
		switch status {
		case "known":
			sig.AILabel = "Known (Manual)"
		case "unknown":
			sig.AILabel = "Unknown (Manual)"
		case "noise":
			sig.AILabel = "Noise (Manual)"
		}
	}
	sig.AIAnalysisDate = time.Now()
	if err := a.store.UpsertScanSignal(sig); err != nil {
		return fmt.Sprintf("Error updating status: %v", err)
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "scan_signal", sig)
	}
	return fmt.Sprintf("Updated %.4f MHz status to %s", float64(sig.FreqHz)/1e6, status)
}
