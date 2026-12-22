package scanner

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"time"

	"twnoaa/pkg/datastore"
	"twnoaa/pkg/decoder"
	"twnoaa/pkg/dsp"
	"twnoaa/pkg/logger"
	"twnoaa/pkg/sdr"
)

const (
	DefaultStepHz            = 1200000 // 1.2 MHz hop (overlaps 1.6 MHz effective span)
	DefaultFFTSize           = 2048
	DefaultFramesPerHop      = 10
	SpectrogramOffsetHz      = 100000 // Tune f - 100 kHz to keep DC spike outside ±50 kHz
	SpectrogramHalfSpanHz    = 50000  // Capture f ± 50 kHz
	SpectrogramCaptureSNRMin = 15.0   // Auto-capture spectrogram when SNR >= 15 dB
)

// Status represents the live state of the spectrum scanner for UI display.
type Status struct {
	State          string  `json:"state"` // "idle" | "scanning" | "capturing" | "calibrating" | "preempted"
	CurrentFreqHz  int     `json:"current_freq_hz"`
	StartFreqHz    int     `json:"start_freq_hz"`
	EndFreqHz      int     `json:"end_freq_hz"`
	ProgressPct    float64 `json:"progress_pct"`
	SignalsFound   int     `json:"signals_found"`
	LastMessage    string  `json:"last_message"`
	PreemptReason  string  `json:"preempt_reason,omitempty"`
	BaselineCount  int     `json:"baseline_count"`
}

// BandLookupFunc resolves a frequency in Hz to localized allocation names, category, and region code.
type BandLookupFunc func(freqHz int, cfg datastore.Config) (allocJA, allocEN, category, region string)

// Scanner orchestrates wideband idle-time RF spectrum scanning and automatic spectrogram capture.
type Scanner struct {
	mu               sync.Mutex
	sdr              *sdr.SDR
	store            *datastore.Store
	bandLookup       BandLookupFunc
	decoderRegistry  *decoder.Registry
	onStatus         func(Status)
	onSignal         func(*datastore.ScanSignal)
	checkpointFreqHz int
	status           Status
}

// SetDecoderRegistry attaches a SignalDecoder registry for Stage 2 candidate matching and quick-probing.
func (sc *Scanner) SetDecoderRegistry(reg *decoder.Registry) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.decoderRegistry = reg
}

// NewScanner creates a new spectrum scanner.
func NewScanner(sdrSvc *sdr.SDR, store *datastore.Store, bandLookup BandLookupFunc) *Scanner {
	return &Scanner{
		sdr:        sdrSvc,
		store:      store,
		bandLookup: bandLookup,
		status: Status{
			State: "idle",
		},
	}
}

// SetCallbacks registers UI event callbacks for status and newly discovered/updated signals.
func (sc *Scanner) SetCallbacks(onStatus func(Status), onSignal func(*datastore.ScanSignal)) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.onStatus = onStatus
	sc.onSignal = onSignal
}

// GetStatus returns the current scanner status snapshot.
func (sc *Scanner) GetStatus() Status {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	st := sc.status
	if sc.store != nil {
		st.BaselineCount = len(sc.store.GetScanBaseline())
	}
	return st
}

// ResetCheckpoint resets the sweep resume position back to the start frequency.
func (sc *Scanner) ResetCheckpoint() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.checkpointFreqHz = 0
}

func (sc *Scanner) emitStatus(st Status) {
	sc.mu.Lock()
	sc.status = st
	cb := sc.onStatus
	if sc.store != nil {
		st.BaselineCount = len(sc.store.GetScanBaseline())
	}
	sc.mu.Unlock()

	if cb != nil {
		cb(st)
	}
}

// RunScan executes wideband spectrum scanning until one full sweep completes or ctx is cancelled.
// If baselineMode is true, detected peaks are saved to the spurious blacklist instead of scan_signals.
func (sc *Scanner) RunScan(ctx context.Context, cfg datastore.Config, baselineMode bool, preemptReason string) error {
	startFreq := cfg.ScanStartFreq
	endFreq := cfg.ScanEndFreq
	if startFreq <= 0 {
		startFreq = 24000000
	}
	if endFreq <= startFreq {
		endFreq = 1766000000
	}
	sampleRate := cfg.SampleRate
	if sampleRate <= 0 {
		sampleRate = 2080000
	}

	sc.mu.Lock()
	curFreq := sc.checkpointFreqHz
	sc.mu.Unlock()
	if baselineMode || curFreq < startFreq || curFreq > endFreq {
		curFreq = startFreq
	}

	modeState := "scanning"
	if baselineMode {
		modeState = "calibrating"
	}

	if err := sc.sdr.StartStream(curFreq, sampleRate, cfg.TunerGain, cfg.TunerGainAuto, cfg.BiasTee, cfg.SimulationMode); err != nil {
		sc.emitStatus(Status{
			State:         "idle",
			StartFreqHz:   startFreq,
			EndFreqHz:     endFreq,
			LastMessage:   fmt.Sprintf("Failed to start SDR: %v", err),
		})
		return err
	}
	defer func() {
		sc.sdr.StopStream()
	}()

	sub := sc.sdr.Subscribe()
	defer sc.sdr.Unsubscribe(sub)

	opts := DefaultDetectOptions()
	if cfg.ScanSNRThreshold > 0 {
		opts.ThresholdDB = cfg.ScanSNRThreshold
	}
	if !baselineMode && sc.store != nil {
		opts.Baseline = sc.store.GetScanBaseline()
	}

	// Process any user-requested re-observations first in normal scan mode
	if !baselineMode && sc.store != nil {
		sc.processPendingReobservations(ctx, sub, cfg, sampleRate, startFreq, endFreq)
	}

	var baselineEntries []datastore.BaselineEntry
	baselineSeen := make(map[int]bool)
	signalsFoundThisRun := 0

	logger.Infof("SCANNER", "Starting %s sweep: %.2f - %.2f MHz (resume=%.2f MHz)",
		modeState, float64(startFreq)/1e6, float64(endFreq)/1e6, float64(curFreq)/1e6)

	for freq := curFreq; freq <= endFreq; freq += DefaultStepHz {
		select {
		case <-ctx.Done():
			if !baselineMode {
				sc.mu.Lock()
				sc.checkpointFreqHz = freq
				sc.mu.Unlock()
			}
			sc.emitStatus(Status{
				State:         "preempted",
				CurrentFreqHz: freq,
				StartFreqHz:   startFreq,
				EndFreqHz:     endFreq,
				ProgressPct:   calcProgress(freq, startFreq, endFreq),
				SignalsFound:  signalsFoundThisRun,
				PreemptReason: preemptReason,
				LastMessage:   fmt.Sprintf("Scan paused at %.3f MHz", float64(freq)/1e6),
			})
			return ctx.Err()
		default:
		}

		sc.emitStatus(Status{
			State:         modeState,
			CurrentFreqHz: freq,
			StartFreqHz:   startFreq,
			EndFreqHz:     endFreq,
			ProgressPct:   calcProgress(freq, startFreq, endFreq),
			SignalsFound:  signalsFoundThisRun,
			LastMessage:   fmt.Sprintf("Scanning %.3f MHz...", float64(freq)/1e6),
		})

		if err := sc.sdr.SetCenterFreq(freq); err != nil {
			logger.Debugf("SCANNER", "Skipping frequency %.3f MHz (tuner error: %v)", float64(freq)/1e6, err)
			continue
		}

		// Settle PLL and drain stale USB buffers
		if !drainSettlingChunks(ctx, sub, 120*time.Millisecond) {
			continue
		}

		frames, ok := collectFFTFrames(ctx, sub, DefaultFramesPerHop, DefaultFFTSize)
		if !ok || len(frames) == 0 {
			continue
		}

		peaks := AnalyzeSweepFrames(freq, sampleRate, frames, opts)
		if len(peaks) == 0 {
			continue
		}

		if baselineMode {
			for _, p := range peaks {
				if !baselineSeen[p.FreqHz] {
					baselineSeen[p.FreqHz] = true
					baselineEntries = append(baselineEntries, datastore.BaselineEntry{
						FreqHz:    p.FreqHz,
						PeakDB:    p.PeakDB,
						SNR:       p.SNR,
						CreatedAt: time.Now(),
					})
					signalsFoundThisRun++
				}
			}
			continue
		}

		for _, p := range peaks {
			sig, needsCapture := sc.recordPeak(p, cfg)
			signalsFoundThisRun++
			if needsCapture {
				sc.emitStatus(Status{
					State:         "capturing",
					CurrentFreqHz: p.FreqHz,
					StartFreqHz:   startFreq,
					EndFreqHz:     endFreq,
					ProgressPct:   calcProgress(freq, startFreq, endFreq),
					SignalsFound:  signalsFoundThisRun,
					LastMessage:   fmt.Sprintf("Capturing spectrogram at %.4f MHz (SNR %.1f dB)...", float64(p.FreqHz)/1e6, p.SNR),
				})
				if imgPath, feat, err := sc.captureSpectrogramWithFeatures(ctx, sub, sig.FreqHz, sampleRate, cfg.ScanCaptureSec, cfg.DataDir); err == nil {
					if imgPath != "" {
						sig.SpectrogramPath = imgPath
						sig.SpectrogramCapturedAt = time.Now()
					}
					if feat != nil {
						sc.applyFeaturesAndMatch(sig, cfg, feat)
					}
					_ = sc.store.UpsertScanSignal(sig)
				}
				// Restore sweep frequency after capture
				_ = sc.sdr.SetCenterFreq(freq)
				_ = drainSettlingChunks(ctx, sub, 100*time.Millisecond)
			}
			sc.notifySignal(sig)
		}
	}

	if baselineMode && sc.store != nil {
		if err := sc.store.SaveScanBaseline(baselineEntries); err != nil {
			return err
		}
		logger.Infof("SCANNER", "Baseline calibration saved %d spurious frequencies", len(baselineEntries))
	} else {
		// Completed full sweep: reset checkpoint to start from beginning next time
		sc.ResetCheckpoint()
	}

	sc.emitStatus(Status{
		State:         "idle",
		CurrentFreqHz: endFreq,
		StartFreqHz:   startFreq,
		EndFreqHz:     endFreq,
		ProgressPct:   100.0,
		SignalsFound:  signalsFoundThisRun,
		LastMessage:   fmt.Sprintf("Sweep complete (%d signals)", signalsFoundThisRun),
	})
	return nil
}

func (sc *Scanner) processPendingReobservations(ctx context.Context, sub chan []byte, cfg datastore.Config, sampleRate, startFreq, endFreq int) {
	signals := sc.store.GetScanSignals()
	for _, sig := range signals {
		if !sig.PendingReobserve {
			continue
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
		sc.emitStatus(Status{
			State:         "capturing",
			CurrentFreqHz: sig.FreqHz,
			StartFreqHz:   startFreq,
			EndFreqHz:     endFreq,
			LastMessage:   fmt.Sprintf("Re-observing %.4f MHz...", float64(sig.FreqHz)/1e6),
		})
		if imgPath, feat, err := sc.captureSpectrogramWithFeatures(ctx, sub, sig.FreqHz, sampleRate, cfg.ScanCaptureSec, cfg.DataDir); err == nil {
			if imgPath != "" {
				sig.SpectrogramPath = imgPath
				sig.SpectrogramCapturedAt = time.Now()
			}
			if feat != nil {
				sc.applyFeaturesAndMatch(sig, cfg, feat)
			}
		}
		sig.PendingReobserve = false
		_ = sc.store.UpsertScanSignal(sig)
		sc.notifySignal(sig)
	}
}

func (sc *Scanner) recordPeak(p DetectedPeak, cfg datastore.Config) (*datastore.ScanSignal, bool) {
	now := time.Now()
	id := fmt.Sprintf("%d", p.FreqHz)

	var sig *datastore.ScanSignal
	isNew := false
	if sc.store != nil {
		if existing, ok := sc.store.GetScanSignal(id); ok {
			sig = existing
		}
	}
	if sig == nil {
		isNew = true
		sig = &datastore.ScanSignal{
			ID:        id,
			FreqHz:    p.FreqHz,
			FirstSeen: now,
		}
	}

	prevHits := sig.HitCount
	sig.HitCount++
	sig.LastSeen = now
	sig.HourlyHits[now.Hour()]++
	sig.WeeklyHourlyHits[int(now.Weekday())][now.Hour()]++
	if p.SNR > sig.MaxSNR {
		sig.MaxSNR = p.SNR
	}
	sig.AvgSNR = math.Round(((sig.AvgSNR*float64(prevHits)+p.SNR)/float64(sig.HitCount))*10) / 10
	if p.BandwidthHz > 0 {
		sig.BandwidthHz = p.BandwidthHz
	}
	sig.Flatness = p.Flatness

	if sc.bandLookup != nil {
		allocJA, allocEN, cat, reg := sc.bandLookup(p.FreqHz, cfg)
		sig.BandAllocation = allocJA
		sig.BandAllocationEN = allocEN
		sig.BandCategory = cat
		sig.BandRegion = reg
	}

	// Run deterministic Stage 0/1/3 classification immediately (preserves existing Features if already captured)
	var baseline []datastore.BaselineEntry
	if sc.store != nil {
		baseline = sc.store.GetScanBaseline()
	}
	var existingFeat *dsp.SignalFeatures
	if sig.HasFeatures && sig.Features != nil {
		existingFeat = sig.Features
	}
	applyClassificationResult(sig, ClassifySignal(sig, cfg, baseline, existingFeat, "ja"))

	if sc.store != nil {
		_ = sc.store.UpsertScanSignal(sig)
	}

	needsCapture := false
	if p.SNR >= SpectrogramCaptureSNRMin {
		if isNew || sig.SpectrogramPath == "" {
			needsCapture = true
		} else if time.Since(sig.SpectrogramCapturedAt) > 24*time.Hour && p.SNR >= sig.MaxSNR {
			needsCapture = true
		}
	}

	return sig, needsCapture
}

func (sc *Scanner) notifySignal(sig *datastore.ScanSignal) {
	sc.mu.Lock()
	cb := sc.onSignal
	sc.mu.Unlock()
	if cb != nil && sig != nil {
		cb(sig)
	}
}

// applyClassificationResult copies Stage 0-3 fields onto a ScanSignal without overwriting manual overrides.
func applyClassificationResult(sig *datastore.ScanSignal, res ClassificationResult) {
	sig.LogicEvaluated = true
	sig.LogicStage = res.Stage
	sig.LogicStatus = res.Status
	sig.LogicLabel = res.Label
	sig.LogicModulation = res.Modulation
	sig.LogicConfidence = res.Confidence
	sig.AnomalyScore = res.AnomalyScore
	sig.SpuriousReason = res.SpuriousReason
	sig.NeedsLLM = res.NeedsLLM
	if res.HasFeatures && res.Features != nil {
		cp := *res.Features
		sig.HasFeatures = true
		sig.Features = &cp
	}
	// Only populate primary status/label when user has not manually overridden it and LLM hasn't already classified it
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
}

func (sc *Scanner) applyFeaturesAndMatch(sig *datastore.ScanSignal, cfg datastore.Config, feat *dsp.SignalFeatures) {
	if sig == nil || feat == nil {
		return
	}
	var baseline []datastore.BaselineEntry
	if sc.store != nil {
		baseline = sc.store.GetScanBaseline()
	}
	res := ClassifySignal(sig, cfg, baseline, feat, "ja")
	applyClassificationResult(sig, res)

	sc.mu.Lock()
	reg := sc.decoderRegistry
	sc.mu.Unlock()
	if reg != nil {
		if dec, score := reg.BestMatch(*feat, 0.50); dec != nil {
			sig.DecoderID = dec.ID()
			sig.DecoderMatchScore = score
			sig.OutputKind = dec.OutputKind()
			if sig.DecodeStatus != "verified" {
				sig.DecodeStatus = "candidate"
			}
		}
	}
}

// captureSpectrogramWithFeatures tunes to (targetFreqHz - 100 kHz) to avoid the DC spike,
// extracts Stage 2 AMC features from the initial I/Q buffer, and saves a ±50 kHz waterfall PNG.
func (sc *Scanner) captureSpectrogramWithFeatures(ctx context.Context, sub chan []byte, targetFreqHz, sampleRate, durationSec int, dataDir string) (string, *dsp.SignalFeatures, error) {
	if durationSec <= 0 {
		durationSec = 10
	}
	if dataDir == "" {
		dataDir = "."
	}

	tunedFreq := targetFreqHz - SpectrogramOffsetHz
	if tunedFreq < 1000000 {
		tunedFreq = targetFreqHz + SpectrogramOffsetHz
	}
	if err := sc.sdr.SetCenterFreq(tunedFreq); err != nil {
		return "", nil, err
	}
	if !drainSettlingChunks(ctx, sub, 120*time.Millisecond) {
		return "", nil, ctx.Err()
	}

	binWidthHz := float64(sampleRate) / float64(DefaultFFTSize)
	centerBin := DefaultFFTSize / 2
	offsetBins := int(math.Round(float64(targetFreqHz-tunedFreq) / binWidthHz))
	halfSpanBins := int(math.Round(float64(SpectrogramHalfSpanHz) / binWidthHz))
	if halfSpanBins < 16 {
		halfSpanBins = 16
	}

	sliceStart := centerBin + offsetBins - halfSpanBins
	sliceEnd := centerBin + offsetBins + halfSpanBins
	if sliceStart < 0 {
		sliceStart = 0
	}
	if sliceEnd >= DefaultFFTSize {
		sliceEnd = DefaultFFTSize - 1
	}

	deadline := time.NewTimer(time.Duration(durationSec) * time.Second)
	defer deadline.Stop()

	var frames [][]float64
	var feat *dsp.SignalFeatures
	for {
		select {
		case <-ctx.Done():
			goto render
		case <-deadline.C:
			goto render
		case buf, ok := <-sub:
			if !ok {
				goto render
			}
			// Extract Stage 2 AMC features from the first valid chunk (up to 32768 samples)
			if feat == nil && len(buf) >= 2048 {
				iq := dsp.BytesToComplex64(buf)
				if len(iq) > 32768 {
					iq = iq[:32768]
				}
				f := dsp.ExtractSignalFeatures(iq, sampleRate, targetFreqHz, float64(targetFreqHz-tunedFreq))
				feat = &f
			}
			spec := dsp.CalculateRawPowerSpectrumDB(buf, DefaultFFTSize)
			if sliceEnd < len(spec) && sliceStart <= sliceEnd {
				row := make([]float64, sliceEnd-sliceStart+1)
				copy(row, spec[sliceStart:sliceEnd+1])
				frames = append(frames, row)
			}
			if len(frames) >= 240 {
				goto render
			}
		}
	}

render:
	if len(frames) < 4 {
		return "", feat, fmt.Errorf("insufficient spectrogram frames (%d)", len(frames))
	}
	fileName := fmt.Sprintf("spec_%d_%s.png", targetFreqHz, time.Now().Format("20060102_150405"))
	outPath := filepath.Join(dataDir, "scans", fileName)
	if err := dsp.RenderSpectrogramPNG(frames, outPath, 0, 0); err != nil {
		return "", feat, err
	}
	logger.Infof("SCANNER", "Saved spectrogram for %.4f MHz (%d frames) -> %s", float64(targetFreqHz)/1e6, len(frames), outPath)
	return outPath, feat, nil
}

func drainSettlingChunks(ctx context.Context, sub chan []byte, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case _, ok := <-sub:
			if !ok {
				return false
			}
		}
	}
}

func collectFFTFrames(ctx context.Context, sub chan []byte, count, fftSize int) ([][]float64, bool) {
	frames := make([][]float64, 0, count)
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()

	for len(frames) < count {
		select {
		case <-ctx.Done():
			return frames, false
		case <-timeout.C:
			return frames, len(frames) > 0
		case buf, ok := <-sub:
			if !ok {
				return frames, false
			}
			frames = append(frames, dsp.CalculateRawPowerSpectrumDB(buf, fftSize))
		}
	}
	return frames, true
}

func calcProgress(cur, start, end int) float64 {
	if end <= start {
		return 0
	}
	pct := float64(cur-start) / float64(end-start) * 100.0
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return math.Round(pct*10) / 10
}
