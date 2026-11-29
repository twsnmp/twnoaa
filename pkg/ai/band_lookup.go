package ai

import (
	_ "embed"
	"encoding/json"
	"sync"
)

//go:embed japan_bands.json
var japanBandsJSON []byte

type japanBandEntry struct {
	StartHz      int    `json:"start_hz"`
	EndHz        int    `json:"end_hz"`
	Allocation   string `json:"allocation"`
	AllocationEN string `json:"allocation_en"`
	Category     string `json:"category"`
}

var (
	bandsOnce sync.Once
	bandsList []japanBandEntry
)

func loadJapanBands() []japanBandEntry {
	bandsOnce.Do(func() {
		_ = json.Unmarshal(japanBandsJSON, &bandsList)
	})
	return bandsList
}

// LookupJapanBand returns the Japanese MIC frequency allocation name and category for a given frequency in Hz.
func LookupJapanBand(freqHz int) (allocation string, category string) {
	bands := loadJapanBands()
	for _, b := range bands {
		if freqHz >= b.StartHz && freqHz <= b.EndHz {
			return b.Allocation, b.Category
		}
	}
	return "その他 / 未分類帯域", "other"
}
