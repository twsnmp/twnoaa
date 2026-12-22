package dsp

import (
	"math"
	"math/rand"
	"testing"
)

func genNoiseIQ(n int, sigma float64, rng *rand.Rand) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		out[i] = complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
	return out
}

func TestExtractSignalFeatures_CW(t *testing.T) {
	const sr = 48000
	const n = 8192
	rng := rand.New(rand.NewSource(1))
	iq := genNoiseIQ(n, 0.01, rng)
	for i := 0; i < n; i++ {
		// Non-zero carrier tone (as seen when offset-tuned away from DC spike)
		ang := 2 * math.Pi * 2500.0 * float64(i) / sr
		iq[i] += complex(float32(0.8*math.Cos(ang)), float32(0.8*math.Sin(ang)))
	}
	f := ExtractSignalFeatures(iq, sr, 144000000, 0)
	if f.EstimatedMod != "CW" {
		t.Fatalf("expected CW, got %s (features=%+v)", f.EstimatedMod, f)
	}
	if f.OBW99Hz >= 1200 {
		t.Fatalf("expected narrow OBW99 < 1200 Hz for CW, got %d", f.OBW99Hz)
	}
}

func TestExtractSignalFeatures_AM(t *testing.T) {
	const sr = 48000
	const n = 8192
	rng := rand.New(rand.NewSource(2))
	iq := genNoiseIQ(n, 0.005, rng)
	for i := 0; i < n; i++ {
		tt := float64(i) / sr
		env := 0.55 * (1.0 + 0.75*math.Sin(2*math.Pi*1000*tt))
		ang := 2 * math.Pi * 3000.0 * tt
		iq[i] += complex(float32(env*math.Cos(ang)), float32(env*math.Sin(ang)))
	}
	f := ExtractSignalFeatures(iq, sr, 118500000, 0)
	if f.EstimatedMod != "AM" {
		t.Fatalf("expected AM, got %s (CV=%.3f, duty=%.3f, obw=%d)", f.EstimatedMod, f.EnvelopeCV, f.DutyCycle, f.OBW99Hz)
	}
}

func TestExtractSignalFeatures_WFMWithPilot(t *testing.T) {
	const sr = 240000
	const n = 16384
	rng := rand.New(rand.NewSource(3))
	iq := genNoiseIQ(n, 0.005, rng)
	phase := 0.0
	for i := 0; i < n; i++ {
		tt := float64(i) / sr
		// Stereo 19 kHz pilot + audio modulation
		msg := 0.3*math.Sin(2*math.Pi*19000*tt) + 0.7*math.Sin(2*math.Pi*1000*tt)
		dev := 60000.0 * msg
		phase += 2 * math.Pi * dev / sr
		iq[i] += complex(float32(0.8*math.Cos(phase)), float32(0.8*math.Sin(phase)))
	}
	f := ExtractSignalFeatures(iq, sr, 80000000, 0)
	if f.EstimatedMod != "WFM" {
		t.Fatalf("expected WFM, got %s (pilotSNR=%.1f, obw=%d, cv=%.3f)", f.EstimatedMod, f.Pilot19kHzSNR, f.OBW99Hz, f.EnvelopeCV)
	}
	if f.Pilot19kHzSNR < 6.0 {
		t.Fatalf("expected 19 kHz pilot SNR >= 6 dB, got %.1f", f.Pilot19kHzSNR)
	}
}

func TestExtractSignalFeatures_2FSK(t *testing.T) {
	const sr = 48000
	const n = 8192
	rng := rand.New(rand.NewSource(4))
	iq := genNoiseIQ(n, 0.005, rng)
	phase := 0.0
	for i := 0; i < n; i++ {
		bit := (i / 40) % 2
		freq := -2400.0
		if bit == 1 {
			freq = 2400.0
		}
		phase += 2 * math.Pi * freq / sr
		iq[i] += complex(float32(0.8*math.Cos(phase)), float32(0.8*math.Sin(phase)))
	}
	f := ExtractSignalFeatures(iq, sr, 144640000, 0)
	if f.InstFreqPeaks != 2 {
		t.Fatalf("expected 2 inst freq peaks for 2-FSK, got %d (features=%+v)", f.InstFreqPeaks, f)
	}
	if f.EstimatedMod != "2FSK" {
		t.Fatalf("expected 2FSK, got %s (features=%+v)", f.EstimatedMod, f)
	}
}

func TestExtractSignalFeatures_4FSK(t *testing.T) {
	const sr = 48000
	const n = 12288
	rng := rand.New(rand.NewSource(5))
	iq := genNoiseIQ(n, 0.005, rng)
	tones := []float64{-3600, -1200, 1200, 3600}
	phase := 0.0
	for i := 0; i < n; i++ {
		sym := (i / 48) % 4
		phase += 2 * math.Pi * tones[sym] / sr
		iq[i] += complex(float32(0.8*math.Cos(phase)), float32(0.8*math.Sin(phase)))
	}
	f := ExtractSignalFeatures(iq, sr, 403000000, 0)
	if f.InstFreqPeaks != 4 {
		t.Fatalf("expected 4 inst freq peaks for 4-FSK, got %d (features=%+v)", f.InstFreqPeaks, f)
	}
	if f.EstimatedMod != "4FSK" {
		t.Fatalf("expected 4FSK, got %s", f.EstimatedMod)
	}
}

func TestExtractSignalFeatures_OOKBurst(t *testing.T) {
	const sr = 200000
	const n = 16384
	rng := rand.New(rand.NewSource(6))
	iq := genNoiseIQ(n, 0.02, rng)
	for i := 0; i < n; i++ {
		if (i/1000)%10 == 0 {
			iq[i] += complex(float32(0.9), 0)
		}
	}
	f := ExtractSignalFeatures(iq, sr, 1090000000, 0)
	if f.EstimatedMod != "OOK" {
		t.Fatalf("expected OOK, got %s (duty=%.3f, kurt=%.3f, cv=%.3f)", f.EstimatedMod, f.DutyCycle, f.AmpKurtosis, f.EnvelopeCV)
	}
}

func TestExtractSignalFeatures_NFM(t *testing.T) {
	const sr = 48000
	const n = 8192
	rng := rand.New(rand.NewSource(7))
	iq := genNoiseIQ(n, 0.005, rng)
	phase := 0.0
	for i := 0; i < n; i++ {
		tt := float64(i) / sr
		// Multi-tone analog-like FM deviation
		msg := 0.5*math.Sin(2*math.Pi*450*tt) + 0.5*math.Sin(2*math.Pi*1150*tt)
		phase += 2 * math.Pi * (3500.0 * msg) / sr
		iq[i] += complex(float32(0.8*math.Cos(phase)), float32(0.8*math.Sin(phase)))
	}
	f := ExtractSignalFeatures(iq, sr, 145000000, 0)
	if f.EstimatedMod != "NFM" && f.EstimatedMod != "2FSK" {
		t.Fatalf("expected NFM (or 2FSK for pure sinusoid), got %s (features=%+v)", f.EstimatedMod, f)
	}
}

func TestExtractSignalFeatures_OFDM(t *testing.T) {
	const sr = 500000
	const n = 8192
	rng := rand.New(rand.NewSource(8))
	// Build wideband flat-top OFDM-like sum of 40 random-phase subcarriers spanning ±120 kHz
	iq := genNoiseIQ(n, 0.005, rng)
	phases := make([]float64, 40)
	for k := range phases {
		phases[k] = rng.Float64() * 2 * math.Pi
	}
	for i := 0; i < n; i++ {
		tt := float64(i) / sr
		var re, im float64
		for k := 0; k < 40; k++ {
			fk := -120000.0 + float64(k)*6000.0
			ang := 2*math.Pi*fk*tt + phases[k]
			re += math.Cos(ang)
			im += math.Sin(ang)
		}
		iq[i] += complex(float32(re/12.0), float32(im/12.0))
	}
	f := ExtractSignalFeatures(iq, sr, 500000000, 0)
	if f.EstimatedMod != "OFDM" {
		t.Fatalf("expected OFDM, got %s (obw=%d, rect=%.2f, cv=%.3f)", f.EstimatedMod, f.OBW99Hz, f.RectFactor, f.EnvelopeCV)
	}
}
