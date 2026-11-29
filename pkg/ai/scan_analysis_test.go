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

func TestParseScanAnalysisResponse(t *testing.T) {
	raw := "```json\n{\"status\":\"unknown\",\"label\":\"謎のパルス波\",\"confidence\":\"medium\",\"analysis_md\":\"### 詳細\\nテスト\"}\n```"
	res := parseScanAnalysisResponse(raw)
	if res.Status != "unknown" || res.Label != "謎のパルス波" || res.Confidence != "medium" {
		t.Fatalf("unexpected parse result: %+v", res)
	}
}
