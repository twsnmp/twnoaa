package ai

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

//go:embed japan_bands.json
var japanBandsJSON []byte

//go:embed us_fcc_bands.json
var usFCCBandsJSON []byte

//go:embed eu_cept_bands.json
var euCEPTBandsJSON []byte

//go:embed itu_r3_bands.json
var ituR3BandsJSON []byte

type bandEntry struct {
	StartHz      int    `json:"start_hz"`
	EndHz        int    `json:"end_hz"`
	Allocation   string `json:"allocation"`
	AllocationEN string `json:"allocation_en"`
	Category     string `json:"category"`
}

// BandMatch holds localized frequency allocation names and resolved region code.
type BandMatch struct {
	AllocationJA string
	AllocationEN string
	Category     string
	Region       string
}

var (
	bandsOnce sync.Once
	jpBands   []bandEntry
	usBands   []bandEntry
	euBands   []bandEntry
	r3Bands   []bandEntry
)

func loadAllBands() {
	bandsOnce.Do(func() {
		_ = json.Unmarshal(japanBandsJSON, &jpBands)
		_ = json.Unmarshal(usFCCBandsJSON, &usBands)
		_ = json.Unmarshal(euCEPTBandsJSON, &euBands)
		_ = json.Unmarshal(ituR3BandsJSON, &r3Bands)
	})
}

// ResolveBandRegion determines the effective band plan region ("jp", "us", "eu", "itu_r3")
// from an explicit setting ("auto" or specific code) and observer coordinates.
func ResolveBandRegion(regionSetting string, lat, lon float64) string {
	r := strings.ToLower(strings.TrimSpace(regionSetting))
	switch r {
	case "jp", "us", "eu", "itu_r3":
		return r
	}

	// Auto-detect from observer coordinates:
	// 1. Japan bounding box
	if lat >= 20.0 && lat <= 46.5 && lon >= 122.0 && lon <= 154.0 {
		return "jp"
	}
	// 2. ITU Region 2 (Americas: roughly lon -170 to -25)
	if lon >= -170.0 && lon <= -25.0 {
		return "us"
	}
	// 3. ITU Region 1 (Europe / Africa / Middle East: roughly lon -25 to +60)
	if lon > -25.0 && lon <= 60.0 {
		return "eu"
	}
	// 4. ITU Region 3 (Asia-Pacific outside Japan)
	return "itu_r3"
}

// LookupBand returns localized allocation names, category, and resolved region for a frequency in Hz.
func LookupBand(freqHz int, regionSetting string, lat, lon float64) BandMatch {
	loadAllBands()
	region := ResolveBandRegion(regionSetting, lat, lon)

	var list []bandEntry
	switch region {
	case "jp":
		list = jpBands
	case "us":
		list = usBands
	case "eu":
		list = euBands
	default:
		list = r3Bands
	}

	for _, b := range list {
		if freqHz >= b.StartHz && freqHz <= b.EndHz {
			return BandMatch{
				AllocationJA: b.Allocation,
				AllocationEN: b.AllocationEN,
				Category:     b.Category,
				Region:       region,
			}
		}
	}
	return BandMatch{
		AllocationJA: "その他 / 未分類帯域",
		AllocationEN: "Other / Unclassified Band",
		Category:     "other",
		Region:       region,
	}
}

// LookupJapanBand preserves backward-compatible Japanese MIC lookup.
func LookupJapanBand(freqHz int) (allocation string, category string) {
	m := LookupBand(freqHz, "jp", 36.0, 139.0)
	return m.AllocationJA, m.Category
}
