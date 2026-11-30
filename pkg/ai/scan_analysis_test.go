package ai

import (
	"strings"
	"testing"

	"twnoaa/pkg/datastore"
)

func TestLookupJapanBand(t *testing.T) {
	alloc, cat := LookupJapanBand(121500000)
	if cat != "aviation" || alloc == "" {
		t.Fatalf("expected aviation band for 121.5 MHz, got category=%q alloc=%q", cat, alloc)
	}

	alloc2, cat2 := LookupJapanBand(922400000)
	if cat2 != "license_free" || alloc2 == "" {
		t.Fatalf("expected license_free band for 922.4 MHz, got category=%q alloc=%q", cat2, alloc2)
	}
}

func TestLookupBandRegional(t *testing.T) {
	// 100.0 MHz: FM broadcast in US/EU, V-Low/Public Mobile in Japan
	us := LookupBand(100000000, "auto", 37.77, -122.41)
	if us.Region != "us" || us.Category != "broadcast" || us.AllocationEN == "" {
		t.Fatalf("expected US broadcast for 100 MHz in San Francisco, got %+v", us)
	}

	eu := LookupBand(868100000, "auto", 51.50, -0.12)
	if eu.Region != "eu" || eu.Category != "license_free" {
		t.Fatalf("expected EU license_free (868 MHz SRD/LoRa) in London, got %+v", eu)
	}

	jp := LookupBand(85100000, "auto", 36.028, 139.533)
	if jp.Region != "jp" || jp.Category != "broadcast" {
		t.Fatalf("expected JP FM broadcast for 85.1 MHz in Saitama, got %+v", jp)
	}
}

func TestParseScanAnalysisResponse(t *testing.T) {
	raw := "```json\n{\"status\":\"unknown\",\"label\":\"謎のパルス波\",\"confidence\":\"medium\",\"analysis_md\":\"### 詳細\\nテスト\"}\n```"
	res := parseScanAnalysisResponse(raw)
	if res.Status != "unknown" || res.Label != "謎のパルス波" || res.Confidence != "medium" {
		t.Fatalf("unexpected parse result: %+v", res)
	}
}

func TestFormatWeeklyHits(t *testing.T) {
	var empty [7][24]int
	if got := formatWeeklyHits(empty); got != "not yet accumulated" {
		t.Fatalf("expected 'not yet accumulated', got %q", got)
	}

	var hits [7][24]int
	hits[1][9] = 3  // Mon
	hits[1][10] = 2 // Mon
	hits[6][22] = 4 // Sat
	got := formatWeeklyHits(hits)
	if got != "Mon:5, Sat:4" {
		t.Fatalf("expected 'Mon:5, Sat:4', got %q", got)
	}
}

func TestParseScanAnalysisLowConfidenceGuardrail(t *testing.T) {
	raw := `{"status":"known","label":"何かの業務無線","confidence":"low","analysis_md":"詳細不明"}`
	res := parseScanAnalysisResponse(raw)
	if res.Status != "unknown" {
		t.Fatalf("expected low-confidence known to be downgraded to unknown, got %q", res.Status)
	}
}

func TestEvaluateSignalExpectations(t *testing.T) {
	// 1. Known standard channel (ISS APRS)
	issSig := &datastore.ScanSignal{
		FreqHz:      145825000,
		BandwidthHz: 12500,
		Flatness:    0.05,
		HitCount:    5,
		MaxSNR:      20.0,
	}
	issMatch := LookupBand(issSig.FreqHz, "jp", 36.0, 139.0)
	issCheck := EvaluateSignalExpectations(issSig, issMatch, false)
	if issCheck.KnownChannel == "" {
		t.Fatalf("expected ISS APRS known channel match")
	}

	// 2. Narrowband carrier inside Digital TV band -> neutral context note (not anomaly flag)
	tvNarrowSig := &datastore.ScanSignal{
		FreqHz:      557137500,
		BandwidthHz: 12500,
		Flatness:    0.04,
		HitCount:    10,
		MaxSNR:      18.0,
	}
	tvMatch := LookupBand(tvNarrowSig.FreqHz, "jp", 36.0, 139.0)
	tvCheck := EvaluateSignalExpectations(tvNarrowSig, tvMatch, true)
	if tvCheck.KnownChannel != "" {
		t.Fatalf("expected no known channel match for 557.1375 MHz, got %q", tvCheck.KnownChannel)
	}
	if len(tvCheck.MismatchFlags) != 0 {
		t.Fatalf("expected no mismatch flag for Digital TV pilot peak, got %+v", tvCheck.MismatchFlags)
	}
	if len(tvCheck.ContextNotes) == 0 || !strings.Contains(tvCheck.ContextNotes[0], "Digital TV") {
		t.Fatalf("expected Digital TV context note, got %+v", tvCheck.ContextNotes)
	}

	// 3. Off-grid ultra-narrow carrier inside FM broadcast band -> mismatch flag
	fmOffGrid := &datastore.ScanSignal{
		FreqHz:      83237500,
		BandwidthHz: 4000,
		Flatness:    0.02,
		HitCount:    20,
		MaxSNR:      20.0,
	}
	fmMatch := LookupBand(fmOffGrid.FreqHz, "jp", 36.0, 139.0)
	fmCheck := EvaluateSignalExpectations(fmOffGrid, fmMatch, true)
	if len(fmCheck.MismatchFlags) == 0 || !strings.Contains(fmCheck.MismatchFlags[0], "Off-grid") {
		t.Fatalf("expected off-grid FM mismatch flag, got %+v", fmCheck.MismatchFlags)
	}

	// 4. RTL-SDR 28.8 MHz crystal harmonic -> spurious hint
	spurSig := &datastore.ScanSignal{
		FreqHz:      288000000,
		BandwidthHz: 2031,
		Flatness:    0.02,
		HitCount:    40,
		MaxSNR:      22.0,
	}
	spurMatch := LookupBand(spurSig.FreqHz, "jp", 36.0, 139.0)
	spurCheck := EvaluateSignalExpectations(spurSig, spurMatch, false)
	if spurCheck.SpuriousHint == "" || !strings.Contains(spurCheck.SpuriousHint, "28.8 MHz") {
		t.Fatalf("expected 28.8 MHz spurious hint, got %q", spurCheck.SpuriousHint)
	}
}
