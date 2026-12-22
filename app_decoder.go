package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"twnoaa/pkg/datastore"
	"twnoaa/pkg/decoder"
	"twnoaa/pkg/dsp"
	"twnoaa/pkg/logger"
	"twnoaa/pkg/scanner"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// DecoderRunStatus represents the live status of Priority 2 decoder capture or quick-probe.
type DecoderRunStatus struct {
	State          string    `json:"state"` // "idle" | "probing" | "decoding" | "preempted"
	DecoderID      string    `json:"decoder_id,omitempty"`
	DecoderName    string    `json:"decoder_name,omitempty"`
	FreqHz         int       `json:"freq_hz,omitempty"`
	SampleRateHz   int       `json:"sample_rate_hz,omitempty"`
	RecordsDecoded int       `json:"records_decoded"`
	LastMessage    string    `json:"last_message"`
	PreemptReason  string    `json:"preempt_reason,omitempty"`
	StartedAt      time.Time `json:"started_at,omitempty"`
}

type pausedDecoderTarget struct {
	decoderID string
	freqHz    int
}

func (a *App) emitDecoderStatus(st DecoderRunStatus) {
	a.decoderMu.Lock()
	a.decoderStatus = st
	a.decoderMu.Unlock()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "decoder_status", st)
	}
}

// GetDecoderCatalog returns registered SignalDecoder plugins for direct quick-start probing/capture.
func (a *App) GetDecoderCatalog() []decoder.DecoderInfo {
	if a.decoderRegistry == nil {
		return []decoder.DecoderInfo{}
	}
	return a.decoderRegistry.ListInfos()
}

// GetDecoderStatus returns the current Priority 2 decoder run status.
func (a *App) GetDecoderStatus() DecoderRunStatus {
	a.decoderMu.Lock()
	defer a.decoderMu.Unlock()
	return a.decoderStatus
}

// StartDecoderCapture starts Priority 2 live decoding for the specified decoder and frequency.
func (a *App) StartDecoderCapture(decoderID string, freqHz int) string {
	if err := a.startDecoderInternal(decoderID, freqHz, false); err != nil {
		return fmt.Sprintf("Failed to start decoder: %v", err)
	}
	return fmt.Sprintf("Started %s at %.3f MHz", decoderID, float64(freqHz)/1e6)
}

// StopDecoderCapture stops any active Priority 2 decoder and clears any paused auto-resume target.
func (a *App) StopDecoderCapture() string {
	a.decoderMu.Lock()
	a.pausedDecoder = nil
	a.decoderMu.Unlock()
	a.stopDecoderIfRunning("Stopped by user")
	return "Decoder stopped"
}

func (a *App) stopDecoderIfRunning(reason string) {
	a.decoderMu.Lock()
	active := a.decoderActive
	cancel := a.decoderCancel
	a.decoderMu.Unlock()

	if !active || cancel == nil {
		return
	}
	logger.Infof("DECODER", "Stopping active decoder (%s)", reason)
	cancel()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.decoderMu.Lock()
		still := a.decoderActive
		a.decoderMu.Unlock()
		if !still {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// startDecoderInternal runs a Priority 2 SignalDecoder while guaranteeing original SDR sample rate
// and gain restoration on normal exit, error, or AOS preemption.
func (a *App) startDecoderInternal(decoderID string, freqHz int, isProbe bool) error {
	if a.decoderRegistry == nil {
		return fmt.Errorf("decoder registry not initialized")
	}
	dec, ok := a.decoderRegistry.Get(decoderID)
	if !ok {
		return fmt.Errorf("unknown decoder: %s", decoderID)
	}
	if freqHz <= 0 {
		freqs := dec.TargetFreqsHz()
		if len(freqs) == 0 {
			return fmt.Errorf("no target frequency configured for %s", decoderID)
		}
		freqHz = freqs[0]
	}

	// Priority 1 check: never preempt active satellite recording
	a.recMu.Lock()
	isRec := a.recording
	a.recMu.Unlock()
	if isRec {
		return fmt.Errorf("satellite recording (Priority 1) is in progress")
	}

	a.scanMu.Lock()
	isManual := a.manualMonitor
	a.scanMu.Unlock()
	if isManual {
		return fmt.Errorf("manual SDR monitor is active")
	}

	// Preempt Priority 3 idle scan if running
	a.stopScannerIfRunning(fmt.Sprintf("Preempted by Priority 2 decoder %s", decoderID))

	// Stop any previously running decoder
	a.stopDecoderIfRunning("Switching decoder")

	cfg := a.store.GetConfig()
	origSampleRate := cfg.SampleRate
	if origSampleRate <= 0 {
		origSampleRate = 2080000
	}
	origGain := cfg.TunerGain
	origAutoGain := cfg.TunerGainAuto
	targetSampleRate := dec.PreferredSampleRateHz()
	if targetSampleRate <= 0 {
		targetSampleRate = origSampleRate
	}

	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	runCtx, cancel := context.WithCancel(baseCtx)

	a.decoderMu.Lock()
	a.decoderActive = true
	a.decoderCancel = cancel
	a.decoderMu.Unlock()

	modeState := "decoding"
	if isProbe {
		modeState = "probing"
	}

	// AOS preemption monitor (Priority 1 always wins)
	preemptCh := make(chan string, 1)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				curCfg := a.store.GetConfig()
				preemptMin := curCfg.ScanPreemptMinutes
				if preemptMin <= 0 {
					preemptMin = 4
				}
				if soon, reason := a.isRecordablePassImminent(curCfg, time.Duration(preemptMin)*time.Minute); soon {
					select {
					case preemptCh <- reason:
					default:
					}
					if !isProbe {
						a.decoderMu.Lock()
						a.pausedDecoder = &pausedDecoderTarget{decoderID: decoderID, freqHz: freqHz}
						a.decoderMu.Unlock()
					}
					logger.Infof("DECODER", "Preempting decoder %s for upcoming satellite pass: %s", decoderID, reason)
					cancel()
					return
				}
			}
		}
	}()

	go func() {
		preemptReason := ""
		recordsCount := 0
		defer func() {
			cancel()
			// Guarantee SDR stream stop & original settings restoration on ALL exit paths
			a.sdrService.StopStream()
			_ = a.sdrService.SetSampleRate(origSampleRate)
			_ = a.sdrService.SetGain(origGain, origAutoGain)

			select {
			case preemptReason = <-preemptCh:
			default:
			}

			a.decoderMu.Lock()
			a.decoderActive = false
			a.decoderCancel = nil
			a.decoderMu.Unlock()

			if preemptReason != "" {
				a.emitDecoderStatus(DecoderRunStatus{
					State:          "preempted",
					DecoderID:      decoderID,
					DecoderName:    dec.DisplayName(),
					FreqHz:         freqHz,
					SampleRateHz:   targetSampleRate,
					RecordsDecoded: recordsCount,
					PreemptReason:  preemptReason,
					LastMessage:    fmt.Sprintf("Paused for %s (auto-resume queued)", preemptReason),
				})
			} else {
				a.emitDecoderStatus(DecoderRunStatus{
					State:          "idle",
					DecoderID:      decoderID,
					DecoderName:    dec.DisplayName(),
					FreqHz:         freqHz,
					RecordsDecoded: recordsCount,
					LastMessage:    fmt.Sprintf("Stopped %s (%d records)", dec.DisplayName(), recordsCount),
				})
			}
		}()

		a.emitDecoderStatus(DecoderRunStatus{
			State:        modeState,
			DecoderID:    decoderID,
			DecoderName:  dec.DisplayName(),
			FreqHz:       freqHz,
			SampleRateHz: targetSampleRate,
			StartedAt:    time.Now(),
			LastMessage:  fmt.Sprintf("Starting %s at %.3f MHz (%d Hz)...", dec.DisplayName(), float64(freqHz)/1e6, targetSampleRate),
		})

		if err := a.sdrService.StartStream(freqHz, targetSampleRate, origGain, origAutoGain, cfg.BiasTee, cfg.SimulationMode); err != nil {
			logger.Errorf("DECODER", "Failed to start SDR for %s: %v", decoderID, err)
			return
		}
		// Ensure rate matches even if stream was already active
		if err := a.sdrService.SetSampleRate(targetSampleRate); err != nil {
			logger.Warnf("DECODER", "SetSampleRate(%d) warning: %v", targetSampleRate, err)
		}
		if err := a.sdrService.SetCenterFreq(freqHz); err != nil {
			logger.Warnf("DECODER", "SetCenterFreq(%d) warning: %v", freqHz, err)
		}
		a.sdrService.ResetBuffer()

		sub := a.sdrService.Subscribe()
		defer a.sdrService.Unsubscribe(sub)

		// Drain stale I/Q buffers after tuning/sample-rate switch before decoding
		drainTimer := time.NewTimer(180 * time.Millisecond)
	drainLoop:
		for {
			select {
			case <-runCtx.Done():
				drainTimer.Stop()
				return
			case <-drainTimer.C:
				break drainLoop
			case _, ok := <-sub:
				if !ok {
					drainTimer.Stop()
					return
				}
			}
		}

		iqCh := make(chan []complex64, 32)
		outCh := make(chan decoder.DecodedRecord, 64)

		a.emitDecoderStatus(DecoderRunStatus{
			State:          modeState,
			DecoderID:      decoderID,
			DecoderName:    dec.DisplayName(),
			FreqHz:         freqHz,
			SampleRateHz:   targetSampleRate,
			RecordsDecoded: 0,
			LastMessage:    fmt.Sprintf("Listening at %.3f MHz... (waiting for frames)", float64(freqHz)/1e6),
		})
		logger.Infof("DECODER", "Listening started: %s at %.4f MHz (sample_rate=%d Hz)", decoderID, float64(freqHz)/1e6, targetSampleRate)

		go func() {
			defer close(iqCh)
			chunks := 0
			dropped := 0
			lastReport := time.Now()
			var peakMag, sumMag float64
			var magSamples int64
			for {
				select {
				case <-runCtx.Done():
					return
				case buf, ok := <-sub:
					if !ok {
						return
					}
					chunks++
					iq := dsp.BytesToComplex64(buf)
					// Sample magnitude stats cheaply (every 64th sample) for diagnostics
					for i := 0; i < len(iq); i += 64 {
						re, im := float64(real(iq[i])), float64(imag(iq[i]))
						m := re*re + im*im
						if m > peakMag {
							peakMag = m
						}
						sumMag += m
						magSamples++
					}
					if time.Since(lastReport) >= 5*time.Second {
						lastReport = time.Now()
						avgRMS := 0.0
						if magSamples > 0 {
							avgRMS = sumMag / float64(magSamples)
						}
						logger.Infof("DECODER", "%s @ %.3f MHz: chunks=%d dropped=%d peak=%.3f avg=%.3f records=%d",
							decoderID, float64(freqHz)/1e6, chunks, dropped, peakMag, avgRMS, recordsCount)
						if recordsCount == 0 {
							a.emitDecoderStatus(DecoderRunStatus{
								State:          modeState,
								DecoderID:      decoderID,
								DecoderName:    dec.DisplayName(),
								FreqHz:         freqHz,
								SampleRateHz:   targetSampleRate,
								RecordsDecoded: 0,
								LastMessage:    fmt.Sprintf("Listening at %.3f MHz (%d chunks, peak=%.2f, 0 records)", float64(freqHz)/1e6, chunks, peakMag),
							})
						}
						peakMag, sumMag, magSamples = 0, 0, 0
					}
					select {
					case iqCh <- iq:
					case <-runCtx.Done():
						return
					default:
						dropped++
					}
				}
			}
		}()

		go func() {
			for rec := range outCh {
				rec.FreqHz = freqHz
				if a.store != nil {
					_ = a.store.SaveDecodedRecord(&rec)
				}
				recordsCount++
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "decoded_record", rec)
				}
				a.emitDecoderStatus(DecoderRunStatus{
					State:          modeState,
					DecoderID:      decoderID,
					DecoderName:    dec.DisplayName(),
					FreqHz:         freqHz,
					SampleRateHz:   targetSampleRate,
					RecordsDecoded: recordsCount,
					LastMessage:    fmt.Sprintf("Decoded: %s", rec.Summary),
				})
			}
		}()

		_ = dec.Decode(runCtx, iqCh, outCh)
		close(outCh)
	}()

	return nil
}

// ProbeSignalDecoder runs a 3-5 second Quick Probe on the target frequency and updates ScanSignal verification status.
func (a *App) ProbeSignalDecoder(decoderID string, freqHz int, durationSec int) map[string]any {
	if durationSec <= 0 {
		durationSec = 4
	}
	if durationSec > 10 {
		durationSec = 10
	}
	if a.decoderRegistry == nil {
		return map[string]any{"ok": false, "error": "decoder registry not initialized"}
	}
	dec, ok := a.decoderRegistry.Get(decoderID)
	if !ok {
		return map[string]any{"ok": false, "error": fmt.Sprintf("unknown decoder: %s", decoderID)}
	}
	if freqHz <= 0 {
		if freqs := dec.TargetFreqsHz(); len(freqs) > 0 {
			freqHz = freqs[0]
		}
	}

	a.recMu.Lock()
	isRec := a.recording
	a.recMu.Unlock()
	if isRec {
		return map[string]any{"ok": false, "error": "satellite recording is in progress"}
	}
	a.decoderMu.Lock()
	isDec := a.decoderActive
	a.decoderMu.Unlock()
	if isDec {
		return map[string]any{"ok": false, "error": "decoder capture is already running"}
	}

	a.stopScannerIfRunning("Quick probe requested")

	cfg := a.store.GetConfig()
	origSampleRate := cfg.SampleRate
	if origSampleRate <= 0 {
		origSampleRate = 2080000
	}
	origGain := cfg.TunerGain
	origAutoGain := cfg.TunerGainAuto
	targetSampleRate := dec.PreferredSampleRateHz()
	if targetSampleRate <= 0 {
		targetSampleRate = origSampleRate
	}

	a.emitDecoderStatus(DecoderRunStatus{
		State:        "probing",
		DecoderID:    decoderID,
		DecoderName:  dec.DisplayName(),
		FreqHz:       freqHz,
		SampleRateHz: targetSampleRate,
		LastMessage:  fmt.Sprintf("Probing %s at %.3f MHz (%ds)...", dec.DisplayName(), float64(freqHz)/1e6, durationSec),
	})

	defer func() {
		a.sdrService.StopStream()
		_ = a.sdrService.SetSampleRate(origSampleRate)
		_ = a.sdrService.SetGain(origGain, origAutoGain)
		a.emitDecoderStatus(DecoderRunStatus{
			State:       "idle",
			LastMessage: "Probe finished",
		})
	}()

	if err := a.sdrService.StartStream(freqHz, targetSampleRate, origGain, origAutoGain, cfg.BiasTee, cfg.SimulationMode); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	_ = a.sdrService.SetSampleRate(targetSampleRate)
	_ = a.sdrService.SetCenterFreq(freqHz)
	a.sdrService.ResetBuffer()

	sub := a.sdrService.Subscribe()
	defer a.sdrService.Unsubscribe(sub)

	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(baseCtx, time.Duration(durationSec)*time.Second)
	defer cancel()

	// Drain stale I/Q buffers right after switching sample rate / center frequency
	drainTimer := time.NewTimer(180 * time.Millisecond)
probeDrain:
	for {
		select {
		case <-probeCtx.Done():
			drainTimer.Stop()
			break probeDrain
		case <-drainTimer.C:
			break probeDrain
		case _, ok := <-sub:
			if !ok {
				drainTimer.Stop()
				break probeDrain
			}
		}
	}

	// Collect up to ~4M complex samples max (~2s at 2 MSPS) in memory for Probe()
	maxSamples := targetSampleRate * 2
	if maxSamples > 4194304 {
		maxSamples = 4194304
	}
	collected := make([]complex64, 0, min(maxSamples, 524288))
	bestConf := 0.0

collectLoop:
	for {
		select {
		case <-probeCtx.Done():
			break collectLoop
		case buf, ok := <-sub:
			if !ok {
				break collectLoop
			}
			chunk := dsp.BytesToComplex64(buf)
			// Check per-chunk immediately for fast burst verification (e.g. ADS-B)
			if c := dec.Probe(probeCtx, chunk); c > bestConf {
				bestConf = c
				if bestConf >= 0.90 {
					break collectLoop
				}
			}
			if len(collected)+len(chunk) <= maxSamples {
				collected = append(collected, chunk...)
			}
		}
	}

	if bestConf < 0.90 && len(collected) > 0 {
		if c := dec.Probe(context.Background(), collected); c > bestConf {
			bestConf = c
		}
	}

	status := "failed"
	if bestConf >= 0.80 {
		status = "verified"
	} else if bestConf >= 0.35 {
		status = "candidate"
	}

	// Persist verification state onto ScanSignal (create a lightweight entry if not previously swept)
	id := fmt.Sprintf("%d", freqHz)
	sig, exists := a.store.GetScanSignal(id)
	if !exists {
		sig = &datastore.ScanSignal{
			ID:        id,
			FreqHz:    freqHz,
			FirstSeen: time.Now(),
			LastSeen:  time.Now(),
			HitCount:  1,
		}
	}
	sig.DecoderID = decoderID
	sig.OutputKind = dec.OutputKind()
	sig.DecodeStatus = status
	sig.ProbeConfidence = bestConf
	sig.ProbeCheckedAt = time.Now()
	if bestConf > sig.DecoderMatchScore {
		sig.DecoderMatchScore = bestConf
	}
	_ = a.store.UpsertScanSignal(sig)
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "scan_signal", sig)
	}

	return map[string]any{
		"ok":         true,
		"decoder_id": decoderID,
		"freq_hz":    freqHz,
		"confidence": bestConf,
		"status":     status,
	}
}

// ReclassifyAllScanSignalsWithLogic re-runs Stage 0-3 deterministic classification on stored ScanSignals.
// Legacy records without Stage 2 I/Q features (HasFeatures == false) safely fall back to Stage 0/1/metadata only.
func (a *App) ReclassifyAllScanSignalsWithLogic(lang string) map[string]any {
	if a.store == nil {
		return map[string]any{"ok": false, "error": "datastore not initialized"}
	}
	cfg := a.store.GetConfig()
	baseline := a.store.GetScanBaseline()
	signals := a.store.GetScanSignals()

	updated := 0
	knownCount := 0
	noiseCount := 0
	candidateCount := 0
	unknownCount := 0

	for _, sig := range signals {
		var feat *dsp.SignalFeatures
		if sig.HasFeatures && sig.Features != nil {
			feat = sig.Features
		}
		res := scanner.ClassifySignal(sig, cfg, baseline, feat, lang)
		sig.LogicEvaluated = true
		sig.LogicStage = res.Stage
		sig.LogicStatus = res.Status
		sig.LogicLabel = res.Label
		sig.LogicModulation = res.Modulation
		sig.LogicConfidence = res.Confidence
		sig.AnomalyScore = res.AnomalyScore
		sig.SpuriousReason = res.SpuriousReason
		sig.NeedsLLM = res.NeedsLLM
		if sig.ClassificationSrc != "manual" && sig.ClassificationSrc != "llm" {
			sig.ClassificationSrc = "logic"
			if res.Status == "known" || res.Status == "noise" {
				sig.AIAnalyzed = true
				sig.AIStatus = res.Status
				sig.AILabel = res.Label
				sig.AIConfidence = "high"
			} else if res.Status == "candidate" && sig.AIStatus == "" {
				sig.AILabel = res.Label
				sig.AIConfidence = "medium"
			}
		}

		// Also populate decoder candidate link for known target frequencies if not yet verified
		if a.decoderRegistry != nil && sig.DecodeStatus != "verified" {
			for _, dec := range a.decoderRegistry.List() {
				for _, tf := range dec.TargetFreqsHz() {
					diff := sig.FreqHz - tf
					if diff < 0 {
						diff = -diff
					}
					if diff <= 200000 && dec.ID() == "adsb" || diff <= 25000 && dec.ID() == "aprs_terrestrial" {
						sig.DecoderID = dec.ID()
						sig.OutputKind = dec.OutputKind()
						if sig.DecodeStatus == "" {
							sig.DecodeStatus = "candidate"
						}
						if sig.DecoderMatchScore < 0.6 {
							sig.DecoderMatchScore = 0.6
						}
					}
				}
			}
		}

		switch res.Status {
		case "known":
			knownCount++
		case "noise":
			noiseCount++
		case "candidate":
			candidateCount++
		default:
			unknownCount++
		}
		_ = a.store.UpsertScanSignal(sig)
		updated++
	}

	return map[string]any{
		"ok":        true,
		"total":     updated,
		"known":     knownCount,
		"noise":     noiseCount,
		"candidate": candidateCount,
		"unknown":   unknownCount,
	}
}

// GetDecodedRecords returns persisted DecodedRecord entries newest first.
func (a *App) GetDecodedRecords(decoderID string, limit int) []*datastore.DecodedRecord {
	if a.store == nil {
		return []*datastore.DecodedRecord{}
	}
	return a.store.GetDecodedRecords(decoderID, limit)
}

// ClearDecodedRecords deletes persisted DecodedRecord entries.
func (a *App) ClearDecodedRecords(decoderID string) string {
	if a.store == nil {
		return "Datastore not initialized"
	}
	if err := a.store.ClearDecodedRecords(decoderID); err != nil {
		return fmt.Sprintf("Failed to clear records: %v", err)
	}
	return "Decoded records cleared"
}

// ExportDecodedRecords exports DecodedRecord entries as JSON or CSV text.
func (a *App) ExportDecodedRecords(decoderID string, format string) string {
	recs := a.GetDecodedRecords(decoderID, 2000)
	if strings.ToLower(format) == "csv" {
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		_ = w.Write([]string{"id", "timestamp", "decoder_id", "freq_hz", "entity_id", "has_loc", "lat", "lon", "altitude_m", "summary", "payload_json"})
		for _, r := range recs {
			pJSON, _ := json.Marshal(r.Payload)
			_ = w.Write([]string{
				r.ID,
				r.Timestamp.Format(time.RFC3339),
				r.DecoderID,
				fmt.Sprintf("%d", r.FreqHz),
				r.EntityID,
				fmt.Sprintf("%t", r.HasLoc),
				fmt.Sprintf("%.6f", r.Lat),
				fmt.Sprintf("%.6f", r.Lon),
				fmt.Sprintf("%.1f", r.AltitudeM),
				r.Summary,
				string(pJSON),
			})
		}
		w.Flush()
		return buf.String()
	}
	raw, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// GetDecoderMonitors returns all saved idle-time decoder monitor registrations.
func (a *App) GetDecoderMonitors() []*datastore.DecoderMonitorEntry {
	if a.store == nil {
		return []*datastore.DecoderMonitorEntry{}
	}
	return a.store.GetDecoderMonitors()
}

// ToggleDecoderMonitor enables or disables idle-time monitoring for a decoder frequency.
func (a *App) ToggleDecoderMonitor(decoderID string, freqHz int, label string, enabled bool) string {
	if a.store == nil {
		return "Datastore not initialized"
	}
	id := fmt.Sprintf("%d", freqHz)
	if enabled {
		entry := &datastore.DecoderMonitorEntry{
			ID:        id,
			DecoderID: decoderID,
			FreqHz:    freqHz,
			Label:     label,
			Enabled:   true,
		}
		if err := a.store.UpsertDecoderMonitor(entry); err != nil {
			return fmt.Sprintf("Error saving monitor: %v", err)
		}
	} else {
		if err := a.store.DeleteDecoderMonitor(id); err != nil {
			return fmt.Sprintf("Error removing monitor: %v", err)
		}
	}
	if sig, ok := a.store.GetScanSignal(id); ok {
		sig.MonitorEnabled = enabled
		if sig.DecoderID == "" {
			sig.DecoderID = decoderID
		}
		_ = a.store.UpsertScanSignal(sig)
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "scan_signal", sig)
		}
	}
	if enabled {
		return fmt.Sprintf("Registered %.3f MHz for idle monitoring", float64(freqHz)/1e6)
	}
	return fmt.Sprintf("Removed %.3f MHz from idle monitoring", float64(freqHz)/1e6)
}
