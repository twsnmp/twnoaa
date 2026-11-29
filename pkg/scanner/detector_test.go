package scanner

import (
	"testing"
	"time"

	"twnoaa/pkg/datastore"
)

func TestAnalyzeSweepFrames_DetectsPersistentNarrowbandAndIgnoresImpulseAndBaseline(t *testing.T) {
	const numBins = 2048
	const sampleRate = 2080000
	const centerFreq = 145000000

	// Build 10 frames with -70 dB noise floor
	frames := make([][]float64, 10)
	for f := 0; f < 10; f++ {
		row := make([]float64, numBins)
		for b := 0; b < numBins; b++ {
			row[b] = -70.0
		}
		// Persistent signal around +100 kHz offset (~98 bins above center 1024)
		sigBin := 1024 + 98
		for d := -2; d <= 2; d++ {
			row[sigBin+d] = -45.0 // +25 dB SNR
		}
		// Persistent spurious signal at -200 kHz offset (will be masked by baseline)
		spuriousBin := 1024 - 197
		row[spuriousBin] = -40.0

		// Single-frame impulse noise at +300 kHz offset (only in frame 3)
		if f == 3 {
			row[1024+295] = -30.0
		}
		// DC spike right at center bin (1024)
		row[1024] = -20.0
		frames[f] = row
	}

	opts := DefaultDetectOptions()
	spuriousFreq := QuantizeFreq(centerFreq-200000, opts.QuantizeStepHz)
	opts.Baseline = []datastore.BaselineEntry{
		{FreqHz: spuriousFreq, PeakDB: -40.0, SNR: 30.0, CreatedAt: time.Now()},
	}

	peaks := AnalyzeSweepFrames(centerFreq, sampleRate, frames, opts)
	if len(peaks) != 1 {
		t.Fatalf("expected 1 detected peak (after filtering DC, impulse, and baseline), got %d: %+v", len(peaks), peaks)
	}

	expectedFreq := QuantizeFreq(centerFreq+100000, opts.QuantizeStepHz)
	if peaks[0].FreqHz != expectedFreq {
		t.Errorf("expected quantized freq %d, got %d", expectedFreq, peaks[0].FreqHz)
	}
	if peaks[0].SNR < 20.0 {
		t.Errorf("expected SNR >= 20 dB, got %.1f", peaks[0].SNR)
	}
}
