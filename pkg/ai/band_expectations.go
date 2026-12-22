package ai

import (
	"fmt"
	"strings"

	"twnoaa/pkg/datastore"
)

type knownChannel struct {
	FreqHz      int
	ToleranceHz int
	Region      string // "" means global, otherwise "jp", "us", "eu"
	NameEN      string
	NameJA      string
}

var standardKnownChannels = []knownChannel{
	{FreqHz: 121500000, ToleranceHz: 25000, NameEN: "Aviation Emergency (121.5 MHz)", NameJA: "航空緊急周波数 (121.5 MHz)"},
	{FreqHz: 131250000, ToleranceHz: 15000, NameEN: "ACARS Aviation Data (131.25 MHz)", NameJA: "航空データ通信 ACARS (131.25 MHz)"},
	{FreqHz: 131450000, ToleranceHz: 15000, NameEN: "ACARS Aviation Data (131.45 MHz)", NameJA: "航空データ通信 ACARS (131.45 MHz)"},
	{FreqHz: 131550000, ToleranceHz: 15000, NameEN: "ACARS Aviation Data (131.55 MHz)", NameJA: "航空データ通信 ACARS (131.55 MHz)"},
	{FreqHz: 137100000, ToleranceHz: 25000, NameEN: "NOAA-19 Weather Satellite APT", NameJA: "NOAA-19 気象衛星 APT"},
	{FreqHz: 137620000, ToleranceHz: 25000, NameEN: "NOAA-15 Weather Satellite APT", NameJA: "NOAA-15 気象衛星 APT"},
	{FreqHz: 137900000, ToleranceHz: 25000, NameEN: "METEOR-M2 LRPT / NOAA-18 APT", NameJA: "METEOR-M2 LRPT / NOAA-18 APT"},
	{FreqHz: 144640000, ToleranceHz: 15000, Region: "jp", NameEN: "APRS Japan (144.64 MHz)", NameJA: "日本 APRS (144.64 MHz)"},
	{FreqHz: 144660000, ToleranceHz: 15000, Region: "jp", NameEN: "APRS Japan (144.66 MHz)", NameJA: "日本 APRS (144.66 MHz)"},
	{FreqHz: 144390000, ToleranceHz: 15000, Region: "us", NameEN: "APRS North America (144.39 MHz)", NameJA: "北米 APRS (144.39 MHz)"},
	{FreqHz: 144800000, ToleranceHz: 15000, Region: "eu", NameEN: "APRS Europe (144.80 MHz)", NameJA: "欧州 APRS (144.80 MHz)"},
	{FreqHz: 145800000, ToleranceHz: 15000, NameEN: "ISS Downlink / SSTV (145.80 MHz)", NameJA: "ISS ダウンリンク / SSTV (145.80 MHz)"},
	{FreqHz: 145825000, ToleranceHz: 15000, NameEN: "ISS APRS Packet (145.825 MHz)", NameJA: "ISS APRS パケット (145.825 MHz)"},
	{FreqHz: 156800000, ToleranceHz: 15000, NameEN: "Marine VHF Ch.16 Distress/Calling", NameJA: "国際VHF Ch.16 (海上遭難・呼出)"},
	{FreqHz: 161975000, ToleranceHz: 15000, NameEN: "AIS Maritime Ch.1 (161.975 MHz)", NameJA: "船舶自動識別 AIS Ch.1 (161.975 MHz)"},
	{FreqHz: 162025000, ToleranceHz: 15000, NameEN: "AIS Maritime Ch.2 (162.025 MHz)", NameJA: "船舶自動識別 AIS Ch.2 (162.025 MHz)"},
	{FreqHz: 404500000, ToleranceHz: 1500000, NameEN: "Meteorological Radiosonde (403-406 MHz)", NameJA: "気象ゾンデ テレメトリ (403-406 MHz)"},
	{FreqHz: 437800000, ToleranceHz: 15000, NameEN: "ISS Cross-Band Repeater (437.80 MHz)", NameJA: "ISS クロスバンドレピータ (437.80 MHz)"},
	{FreqHz: 1090000000, ToleranceHz: 200000, NameEN: "ADS-B Aircraft Transponder (1090 MHz)", NameJA: "航空機 ADS-B トランスポンダ (1090 MHz)"},
	{FreqHz: 1575420000, ToleranceHz: 500000, NameEN: "GNSS GPS L1 / QZSS (1575.42 MHz)", NameJA: "測位衛星 GPS L1 / みちびき (1575.42 MHz)"},
}

// SignalExpectationCheck holds precise known-channel matches, spurious hints, and physical/temporal anomaly hints.
type SignalExpectationCheck struct {
	KnownChannel  string
	SpuriousHint  string
	ContextNotes  []string
	MismatchFlags []string
	PromptSummary string
}

// MatchClockSpurious checks if freqHz is close to a harmonic of common RTL-SDR (28.8 MHz) or USB/PC (48 MHz / 480 MHz) clocks.
func MatchClockSpurious(freqHz int, bwHz int, flatness float64, isEN bool) string {
	// Clock harmonics typically appear as very sharp, narrowband CW spikes
	if bwHz > 15000 || (flatness > 0 && flatness >= 0.08) {
		return ""
	}
	const tolHz = 15000
	clocks := []struct {
		baseHz int
		nameJA string
		nameEN string
	}{
		{28800000, "RTL-SDR 水晶発振子 (28.8 MHz)", "RTL-SDR Crystal Oscillator (28.8 MHz)"},
		{48000000, "USB/PC クロック (48.0 MHz)", "USB/PC Clock (48.0 MHz)"},
		{480000000, "USB 2.0 高速クロック (480.0 MHz)", "USB 2.0 High-Speed Clock (480.0 MHz)"},
	}
	for _, clk := range clocks {
		n := (freqHz + clk.baseHz/2) / clk.baseHz
		if n < 1 {
			continue
		}
		harmonic := n * clk.baseHz
		diff := freqHz - harmonic
		if diff < 0 {
			diff = -diff
		}
		if diff <= tolHz {
			if isEN {
				return fmt.Sprintf("Matches %dth harmonic of %s (%.3f MHz) with sharp narrowband profile — strong candidate for internal spurious/noise",
					n, clk.nameEN, float64(harmonic)/1e6)
			}
			return fmt.Sprintf("%s の第%d高調波 (%.3f MHz) と一致する鋭い狭帯域信号 — 内部スプリアス/ノイズの強い候補",
				clk.nameJA, n, float64(harmonic)/1e6)
		}
	}
	return ""
}

// MatchKnownChannel checks if freqHz matches a well-known standard channel for the given region.
func MatchKnownChannel(freqHz int, region string, isEN bool) string {
	for _, ch := range standardKnownChannels {
		if ch.Region != "" && ch.Region != region {
			continue
		}
		diff := freqHz - ch.FreqHz
		if diff < 0 {
			diff = -diff
		}
		if diff <= ch.ToleranceHz {
			if isEN {
				return ch.NameEN
			}
			return ch.NameJA
		}
	}
	return ""
}

// EvaluateSignalExpectations compares observed physical/temporal metrics against band expectations.
func EvaluateSignalExpectations(sig *datastore.ScanSignal, match BandMatch, isEN bool) SignalExpectationCheck {
	if sig == nil {
		return SignalExpectationCheck{}
	}

	knownCh := MatchKnownChannel(sig.FreqHz, match.Region, isEN)
	spuriousHint := MatchClockSpurious(sig.FreqHz, sig.BandwidthHz, sig.Flatness, isEN)
	var notes []string
	var flags []string

	// 1. Bandwidth & Channel Grid vs Band Allocation consistency checks
	if match.Category == "broadcast" {
		if sig.FreqHz >= 470000000 && sig.BandwidthHz > 0 && sig.BandwidthHz < 50000 {
			// In 2.08 MSPS sweep using median noise floor, wideband 6 MHz ISDB-T/DVB-T OFDM elevates the median
			// and only narrowband pilot/TMCC carriers appear above threshold.
			if isEN {
				notes = append(notes, "Wideband Digital TV band (~6 MHz OFDM): 2.08 MSPS median-floor scanning often detects only narrowband pilot/TMCC carriers inside an active TV channel")
			} else {
				notes = append(notes, "広帯域地デジ帯(約6MHz幅OFDM): 2.08MSPSスキャンの中央値フロア推定では、放送波全体がフロアを押し上げ、TMCC/パイロット等の狭帯域成分のみがピーク検出されることがあります")
			}
		} else if sig.FreqHz >= 76000000 && sig.FreqHz <= 108000000 {
			// Check if frequency aligns with 100 kHz FM broadcast channel grid
			on100kGrid := (sig.FreqHz % 100000) == 0
			if sig.BandwidthHz > 0 && sig.BandwidthHz < 10000 && !on100kGrid {
				if isEN {
					flags = append(flags, "Off-grid ultra-narrow carrier (<10 kHz, off 100 kHz FM channel step) inside FM broadcast band")
				} else {
					flags = append(flags, "帯域・グリッド不整合: FM放送帯の100kHzチャンネル間隔から外れた超狭帯域キャリア(<10kHz)であり正規のFM放送局と一致しません")
				}
			} else if sig.BandwidthHz > 0 && sig.BandwidthHz < 30000 && on100kGrid {
				if isEN {
					notes = append(notes, "Aligned with 100 kHz FM broadcast grid; time-averaged -6dB bandwidth can appear <30 kHz during speech/quiet passages")
				} else {
					notes = append(notes, "FM放送の100kHzチャンネル間隔に一致（トーク・無音区間では時間平均-6dB帯域幅が30kHz未満に見えることがあります）")
				}
			}
		}
	}

	if match.Category == "mobile_cellular" && sig.BandwidthHz > 0 && sig.BandwidthHz < 100000 {
		if isEN {
			notes = append(notes, "Wideband LTE/5G cellular band: 2.08 MSPS median-floor scanning often detects only narrowband synchronization/reference carriers (PSS/CRS) of an active base station")
		} else {
			notes = append(notes, "広帯域LTE/5G携帯帯: 2.08MSPSスキャンの中央値フロア推定では、基地局波の同期信号/参照信号(PSS/CRS)等の狭帯域成分のみがピーク検出されることがあります")
		}
	}

	// 2. Protected / guard bands where unexpected narrowband carriers warrant investigation
	if knownCh == "" && spuriousHint == "" {
		if (sig.FreqHz >= 406000000 && sig.FreqHz <= 406100000) ||
			(sig.FreqHz >= 1400000000 && sig.FreqHz <= 1427000000) {
			if isEN {
				flags = append(flags, "Signal detected inside a protected / guard band (EPIRB or Radio Astronomy) — requires investigation")
			} else {
				flags = append(flags, "保護・ガード帯域（EPIRB遭難警報または電波天文帯）内での検出であり、要調査信号です")
			}
		}
	}

	// 3. Temporal persistence info (informational, not automatic anomaly)
	activeHours := 0
	for _, c := range sig.HourlyHits {
		if c > 0 {
			activeHours++
		}
	}
	if activeHours >= 20 && sig.HitCount >= 20 {
		if isEN {
			notes = append(notes, fmt.Sprintf("Nearly 24h continuous presence (%d/24h active) — consistent with broadcast, ATIS/beacon, repeater control, LPWA gateway, or continuous local spur", activeHours))
		} else {
			notes = append(notes, fmt.Sprintf("ほぼ24時間連続出現 (%d/24時間) — 放送局、ATIS/ビーコン、レピータ制御、LPWA集約局、または常時機器スプリアスに該当するパターンです", activeHours))
		}
	}

	var b strings.Builder
	if knownCh != "" {
		b.WriteString(fmt.Sprintf("- Standard Reference Channel Match: %s\n", knownCh))
	} else {
		b.WriteString("- Standard Reference Channel Match: None (not in fixed reference list such as NOAA/ISS/AIS/ADS-B)\n")
	}
	if spuriousHint != "" {
		b.WriteString(fmt.Sprintf("- Clock Spurious Check: %s\n", spuriousHint))
	}
	if len(notes) > 0 {
		b.WriteString("- Physical/Scan Context Notes:\n")
		for _, n := range notes {
			b.WriteString(fmt.Sprintf("  * %s\n", n))
		}
	}
	if len(flags) > 0 {
		b.WriteString("- Physical/Temporal Anomaly Hints:\n")
		for _, f := range flags {
			b.WriteString(fmt.Sprintf("  * %s\n", f))
		}
	} else {
		b.WriteString("- Physical/Temporal Anomaly Hints: None detected\n")
	}

	return SignalExpectationCheck{
		KnownChannel:  knownCh,
		SpuriousHint:  spuriousHint,
		ContextNotes:  notes,
		MismatchFlags: flags,
		PromptSummary: strings.TrimSpace(b.String()),
	}
}
