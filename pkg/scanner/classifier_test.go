package scanner

import (
	"testing"

	"twnoaa/pkg/datastore"
	"twnoaa/pkg/dsp"
)

func TestClassifySignal_Stage0ClockHarmonic(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	sig := &datastore.ScanSignal{
		ID:          "144000000",
		FreqHz:      144000000, // 28.8 * 5 = 144.0 MHz, 48.0 * 3 = 144.0 MHz
		BandwidthHz: 4000,
		Flatness:    0.02,
	}
	res := ClassifySignal(sig, cfg, nil, nil, "ja")
	if res.Stage != 0 || res.Status != "noise" || res.NeedsLLM {
		t.Fatalf("expected Stage 0 noise without LLM, got %+v", res)
	}
}

func TestClassifySignal_Stage0USB480Harmonic(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	sig := &datastore.ScanSignal{
		ID:          "960000000",
		FreqHz:      960000000, // 480 * 2 = 960.0 MHz
		BandwidthHz: 3000,
		Flatness:    0.01,
	}
	res := ClassifySignal(sig, cfg, nil, nil, "en")
	if res.Stage != 0 || res.Status != "noise" || res.NeedsLLM {
		t.Fatalf("expected Stage 0 USB harmonic noise, got %+v", res)
	}
}

func TestClassifySignal_Stage0Baseline(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp"}
	baseline := []datastore.BaselineEntry{{FreqHz: 150125000, SNR: 20}}
	sig := &datastore.ScanSignal{FreqHz: 150125000, BandwidthHz: 12500}
	res := ClassifySignal(sig, cfg, baseline, nil, "en")
	if res.Stage != 0 || res.Status != "noise" || res.NeedsLLM {
		t.Fatalf("expected baseline exclusion, got %+v", res)
	}
}

func TestClassifySignal_Stage0UltraNarrowCWOnlyWithFeatures(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	sig := &datastore.ScanSignal{FreqHz: 152112500, BandwidthHz: 12500, Flatness: 0.2}

	// Without Stage 2 I/Q features: must NOT falsely classify as ultra-narrow CW noise
	resNoFeat := ClassifySignal(sig, cfg, nil, nil, "en")
	if resNoFeat.Status == "noise" {
		t.Fatalf("must not classify legacy signal without features as noise, got %+v", resNoFeat)
	}

	// With Stage 2 features showing <500 Hz pure CW
	feat := &dsp.SignalFeatures{OBW99Hz: 300, EnvelopeCV: 0.05, DutyCycle: 1.0, EstimatedMod: "CW"}
	resWithFeat := ClassifySignal(sig, cfg, nil, feat, "en")
	if resWithFeat.Stage != 0 || resWithFeat.Status != "noise" {
		t.Fatalf("expected Stage 0 ultra-narrow CW noise with features, got %+v", resWithFeat)
	}
}

func TestClassifySignal_KnownAPRSImmediate(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	sig := &datastore.ScanSignal{
		FreqHz:      144640000,
		BandwidthHz: 12500,
		Flatness:    0.15,
		HitCount:    10,
	}
	res := ClassifySignal(sig, cfg, nil, nil, "ja")
	if res.Status != "known" || res.Confidence < 75 || res.NeedsLLM {
		t.Fatalf("expected known APRS (>=75%%, no LLM), got %+v", res)
	}
}

func TestClassifySignal_KnownADSBWithOOKFeatures(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	sig := &datastore.ScanSignal{
		FreqHz:      1090000000,
		BandwidthHz: 200000,
		Flatness:    0.25,
	}
	feat := &dsp.SignalFeatures{
		OBW99Hz:      180000,
		EnvelopeCV:   1.2,
		AmpKurtosis:  8.5,
		DutyCycle:    0.15,
		EstimatedMod: "OOK",
	}
	res := ClassifySignal(sig, cfg, nil, feat, "en")
	if res.Status != "known" || res.Confidence < 75 || res.NeedsLLM {
		t.Fatalf("expected known ADS-B, got %+v", res)
	}
}

func TestClassifySignal_ProtectedBandRoutesToLLM(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	// 1410 MHz is inside the 1400-1427 MHz protected radio astronomy band
	sig := &datastore.ScanSignal{
		FreqHz:      1410000000,
		BandwidthHz: 12500,
		Flatness:    0.2,
	}
	res := ClassifySignal(sig, cfg, nil, nil, "en")
	if res.Status != "unknown" || !res.NeedsLLM {
		t.Fatalf("expected protected band signal routed to LLM, got %+v", res)
	}
}

func TestClassifySignal_CandidateMiddleConfidence(t *testing.T) {
	cfg := datastore.Config{ScanRegion: "jp", ObserverLat: 36.0, ObserverLon: 139.5}
	// Non-known amateur frequency on exact 12.5 kHz step -> Stage 1 score ~57 -> candidate
	sig := &datastore.ScanSignal{
		FreqHz:      145250000,
		BandwidthHz: 12500,
		Flatness:    0.15,
	}
	res := ClassifySignal(sig, cfg, nil, nil, "en")
	if res.Status != "candidate" {
		t.Fatalf("expected candidate (40-74%%), got %+v", res)
	}
}
