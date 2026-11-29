package ai

import "testing"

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
