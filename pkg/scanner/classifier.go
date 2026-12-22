package scanner

import (
	"fmt"
	"math"

	"twnoaa/pkg/ai"
	"twnoaa/pkg/datastore"
	"twnoaa/pkg/dsp"
)

// ClassificationResult holds the deterministic output of the Stage 0-3 logic pipeline.
type ClassificationResult struct {
	Stage          int                 `json:"stage"`           // 0, 1, 2, or 3
	Status         string              `json:"status"`          // "known" | "candidate" | "unknown" | "noise"
	Label          string              `json:"label"`
	Modulation     string              `json:"modulation"`
	Confidence     int                 `json:"confidence"`      // 0 - 100
	AnomalyScore   int                 `json:"anomaly_score"`   // 0 - 100
	SpuriousReason string              `json:"spurious_reason,omitempty"`
	NeedsLLM       bool                `json:"needs_llm"`
	HasFeatures    bool                `json:"has_features"`
	RasterScore    float64             `json:"raster_score"`    // 0.0 - 1.0
	KnownChannel   string              `json:"known_channel,omitempty"`
	Features       *dsp.SignalFeatures `json:"features,omitempty"`
}

// ClassifySignal runs the 4-stage deterministic Logic-First pipeline on a ScanSignal.
// If features is nil (e.g., legacy DB records re-evaluated without I/Q), Stage 2 is safely skipped
// so zero-valued features never cause false CW/OOK/noise classifications.
func ClassifySignal(sig *datastore.ScanSignal, cfg datastore.Config, baseline []datastore.BaselineEntry, features *dsp.SignalFeatures, lang string) ClassificationResult {
	res := ClassificationResult{
		Stage:      0,
		Status:     "unknown",
		Modulation: "UNKNOWN",
		NeedsLLM:   true,
	}
	if sig == nil {
		return res
	}
	isEN := lang == "en"

	if features != nil {
		cp := *features
		res.Features = &cp
		res.HasFeatures = true
		if cp.EstimatedMod != "" {
			res.Modulation = cp.EstimatedMod
		}
	}

	// ---- Stage 0: Hard spurious exclusion ----
	if isInBaseline(sig.FreqHz, baseline, 15000) {
		res.Stage = 0
		res.Status = "noise"
		res.Confidence = 98
		res.AnomalyScore = 0
		res.NeedsLLM = false
		res.SpuriousReason = "baseline_spurious"
		if isEN {
			res.Label = "Noise Baseline Spurious"
		} else {
			res.Label = "ノイズ基準スプリアス"
		}
		return res
	}

	if reason := ai.MatchClockSpurious(sig.FreqHz, sig.BandwidthHz, sig.Flatness, isEN); reason != "" {
		res.Stage = 0
		res.Status = "noise"
		res.Confidence = 92
		res.AnomalyScore = 0
		res.NeedsLLM = false
		res.SpuriousReason = reason
		if isEN {
			res.Label = "Internal Clock Harmonic"
		} else {
			res.Label = "内部クロック高調波"
		}
		return res
	}

	// Ultra-narrow unmodulated CW carrier (< 500 Hz) — only when Stage 2 I/Q features are actually present
	if features != nil && features.OBW99Hz > 0 && features.OBW99Hz < 500 && features.EnvelopeCV < 0.15 && features.DutyCycle >= 0.90 {
		// Do not suppress known legitimate beacon/amateur channels accidentally
		match := ai.LookupBand(sig.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
		if ai.MatchKnownChannel(sig.FreqHz, match.Region, isEN) == "" {
			res.Stage = 0
			res.Status = "noise"
			res.Confidence = 85
			res.AnomalyScore = 10
			res.NeedsLLM = false
			res.SpuriousReason = "ultra_narrow_cw_carrier"
			if isEN {
				res.Label = "Unmodulated CW Carrier (<500Hz)"
			} else {
				res.Label = "極狭帯域CWキャリア (<500Hz)"
			}
			return res
		}
	}

	// ---- Stage 1: Precision frequency x channel raster x known channel lookup ----
	match := ai.LookupBand(sig.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)
	expectation := ai.EvaluateSignalExpectations(sig, match, isEN)
	res.KnownChannel = expectation.KnownChannel
	res.RasterScore = computeRasterScore(sig.FreqHz, match.Category)
	res.Stage = 1

	score := 20.0
	anomaly := 0.0

	if expectation.KnownChannel != "" {
		score += 55.0
	} else if match.Category != "" && match.Category != "other" {
		score += 22.0
	}

	// Channel raster alignment contribution
	score += res.RasterScore * 15.0

	// Penalize explicit anomaly flags from band expectations (e.g., off-grid FM carrier, protected band)
	if len(expectation.MismatchFlags) > 0 {
		anomaly += float64(len(expectation.MismatchFlags)) * 50.0
		score -= 20.0
	}

	// Special case: Wide FM broadcast band (76-95 MHz JP, 88-108 MHz US/EU) on 100 kHz / 200 kHz grid
	inWFM := (match.Region == "jp" && sig.FreqHz >= 76000000 && sig.FreqHz <= 95000000) ||
		(sig.FreqHz >= 88000000 && sig.FreqHz <= 108000000)
	if inWFM && (sig.FreqHz%100000 == 0) && len(expectation.MismatchFlags) == 0 {
		score += 20.0
		if expectation.KnownChannel == "" {
			if isEN {
				res.KnownChannel = "FM Broadcast Channel"
			} else {
				res.KnownChannel = "FM放送チャンネル"
			}
		}
	}

	// ---- Stage 2: Physical modulation consistency (ONLY if I/Q features were captured) ----
	if features != nil {
		res.Stage = 2
		mod := features.EstimatedMod
		res.Modulation = mod

		// Bonus for expected modulation in known bands / categories
		if features.Pilot19kHzSNR >= 6.0 && inWFM {
			score += 25.0
		}
		if features.Tone1200SNR >= 6.0 && features.Tone2200SNR >= 6.0 {
			score += 20.0
		}
		switch match.Category {
		case "broadcast":
			if mod == "WFM" || mod == "OFDM" {
				score += 18.0
			} else if mod == "CW" {
				anomaly += 30.0
			}
		case "aviation":
			if mod == "AM" || mod == "OOK" {
				score += 18.0
			}
		case "amateur", "satellite", "marine":
			if mod == "NFM" || mod == "2FSK" || mod == "4FSK" || mod == "CW" {
				score += 15.0
			}
		case "mobile_cellular":
			if mod == "OFDM" {
				score += 18.0
			}
		}
		if mod == "OOK" && sig.FreqHz >= 1089800000 && sig.FreqHz <= 1090200000 {
			score += 20.0
		}
	}

	// ---- Stage 3: Temporal stability + Confidence scoring & LLM routing ----
	res.Stage = 3
	activeHours := 0
	for _, c := range sig.HourlyHits {
		if c > 0 {
			activeHours++
		}
	}
	activeDays := 0
	for _, hours := range sig.WeeklyHourlyHits {
		daySum := 0
		for _, c := range hours {
			daySum += c
		}
		if daySum > 0 {
			activeDays++
		}
	}
	if sig.HitCount >= 5 {
		score += 5.0
	}
	if activeHours >= 6 {
		score += 5.0
	}
	if activeDays >= 2 {
		score += 5.0
	}

	// Slight caution for flat broadband noise
	if sig.Flatness > 0.72 {
		res.Status = "noise"
		res.Confidence = 80
		res.AnomalyScore = 0
		res.NeedsLLM = false
		if isEN {
			res.Label = "Broadband Flat Noise"
		} else {
			res.Label = "広帯域フラットノイズ"
		}
		return res
	}

	// Clamp scores to [0, 100]
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	if anomaly < 0 {
		anomaly = 0
	}
	if anomaly > 100 {
		anomaly = 100
	}

	res.Confidence = int(math.Round(score))
	res.AnomalyScore = int(math.Round(anomaly))

	// Build concise descriptive label
	res.Label = buildLogicLabel(res.KnownChannel, match, res.Modulation, res.HasFeatures, isEN)

	// Routing thresholds:
	// - Anomaly >= 50 or Confidence < 40 -> "unknown" (route to LLM)
	// - Confidence >= 75 -> "known" (immediate logic decision, skip LLM)
	// - Confidence 40..74 -> "candidate" (probe target if decoder matches)
	switch {
	case res.AnomalyScore >= 50 || res.Confidence < 40:
		res.Status = "unknown"
		res.NeedsLLM = true
	case res.Confidence >= 75:
		res.Status = "known"
		res.NeedsLLM = false
	default:
		res.Status = "candidate"
		res.NeedsLLM = false
	}

	return res
}

func computeRasterScore(freqHz int, category string) float64 {
	var steps []int
	switch category {
	case "broadcast":
		steps = []int{200000, 100000}
	case "aviation":
		steps = []int{25000, 8333}
	default:
		steps = []int{25000, 12500, 6250}
	}

	best := 0.0
	for _, st := range steps {
		if st <= 0 {
			continue
		}
		rem := freqHz % st
		if rem > st/2 {
			rem = st - rem
		}
		norm := 1.0 - float64(rem)/float64(st/2)
		if norm < 0 {
			norm = 0
		}
		if norm > best {
			best = norm
		}
	}
	return math.Round(best*100) / 100
}

func buildLogicLabel(knownCh string, match ai.BandMatch, mod string, hasFeatures bool, isEN bool) string {
	base := knownCh
	if base == "" {
		if isEN && match.AllocationEN != "" {
			base = match.AllocationEN
		} else if match.AllocationJA != "" {
			base = match.AllocationJA
		}
	}
	if base == "" {
		if isEN {
			base = "Unclassified Signal"
		} else {
			base = "未分類信号"
		}
	}
	// Truncate long allocation strings concisely
	runes := []rune(base)
	if len(runes) > 28 {
		base = string(runes[:27]) + "…"
	}
	if hasFeatures && mod != "" && mod != "UNKNOWN" {
		return fmt.Sprintf("%s [%s]", base, mod)
	}
	return base
}
