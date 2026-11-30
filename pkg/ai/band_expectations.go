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
	{FreqHz: 437800000, ToleranceHz: 15000, NameEN: "ISS Cross-Band Repeater (437.80 MHz)", NameJA: "ISS クロスバンドレピータ (437.80 MHz)"},
	{FreqHz: 1090000000, ToleranceHz: 200000, NameEN: "ADS-B Aircraft Transponder (1090 MHz)", NameJA: "航空機 ADS-B トランスポンダ (1090 MHz)"},
	{FreqHz: 1575420000, ToleranceHz: 500000, NameEN: "GNSS GPS L1 / QZSS (1575.42 MHz)", NameJA: "測位衛星 GPS L1 / みちびき (1575.42 MHz)"},
}

// SignalExpectationCheck holds precise known-channel matches and physical/temporal anomaly hints.
type SignalExpectationCheck struct {
	KnownChannel  string
	MismatchFlags []string
	PromptSummary string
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
	var flags []string

	// 1. Bandwidth vs Band Allocation consistency checks
	if match.Category == "broadcast" {
		if sig.FreqHz >= 470000000 && sig.BandwidthHz > 0 && sig.BandwidthHz < 50000 {
			if isEN {
				flags = append(flags, "Bandwidth mismatch: narrowband carrier (<50 kHz) inside wideband Digital TV band (expected ~6 MHz OFDM)")
			} else {
				flags = append(flags, "帯域幅不整合: 地デジ放送帯(通常6MHz幅のOFDM)に対し、極めて狭い帯域幅(<50kHz)の信号であり正規の放送波と一致しません")
			}
		} else if sig.FreqHz >= 76000000 && sig.FreqHz <= 108000000 && sig.BandwidthHz > 0 && sig.BandwidthHz < 30000 {
			if isEN {
				flags = append(flags, "Bandwidth mismatch: very narrow signal (<30 kHz) inside FM broadcast band (expected ~150-200 kHz)")
			} else {
				flags = append(flags, "帯域幅不整合: FM放送帯(通常150〜200kHz幅)に対し、帯域幅が極端に狭く正規のFM放送局と一致しません")
			}
		}
	}

	if match.Category == "mobile_cellular" && sig.BandwidthHz > 0 && sig.BandwidthHz < 100000 {
		if isEN {
			flags = append(flags, "Bandwidth mismatch: narrowband carrier (<100 kHz) inside wideband cellular LTE/5G band")
		} else {
			flags = append(flags, "帯域幅不整合: 携帯電話(LTE/5G)の広帯域割当に対し、狭帯域(<100kHz)の単一信号であり基地局波と一致しません")
		}
	}

	// 2. Temporal persistence vs Intermittent service band checks
	activeHours := 0
	for _, c := range sig.HourlyHits {
		if c > 0 {
			activeHours++
		}
	}
	if activeHours >= 20 && sig.HitCount >= 20 {
		switch match.Category {
		case "aviation", "amateur", "license_free", "maritime", "public_safety":
			if knownCh == "" {
				if isEN {
					flags = append(flags, fmt.Sprintf("Temporal anomaly: nearly 24h continuous presence (%d/24h active) in an intermittent-use band", activeHours))
				} else {
					flags = append(flags, fmt.Sprintf("時間パターン異常: 間欠利用が主体の帯域にもかかわらず24時間ほぼ連続出現(%d/24時間)しており、未知の常時送信源や機器漏洩の可能性があります", activeHours))
				}
			}
		}
	}

	// 3. Sharp unattributed carrier
	if knownCh == "" && sig.Flatness > 0 && sig.Flatness < 0.08 && sig.BandwidthHz > 0 && sig.BandwidthHz <= 15000 {
		if isEN {
			flags = append(flags, "Sharp narrowband carrier not matching any standard reference frequency")
		} else {
			flags = append(flags, "標準既知周波数に非該当の鋭い狭帯域キャリア(単一周波数だけでは送信元の特定が困難)")
		}
	}

	// 4. Newly appeared / transient strong signal
	if knownCh == "" && sig.HitCount <= 2 && sig.MaxSNR >= 18.0 {
		if isEN {
			flags = append(flags, fmt.Sprintf("Transient/new strong signal (only %d detections, Max SNR %.1f dB)", sig.HitCount, sig.MaxSNR))
		} else {
			flags = append(flags, fmt.Sprintf("新出/突発の高SNR信号(検出%d回, 最大SNR %.1f dB)のため継続監視が推奨されます", sig.HitCount, sig.MaxSNR))
		}
	}

	var b strings.Builder
	if knownCh != "" {
		b.WriteString(fmt.Sprintf("- Standard Reference Channel Match: %s\n", knownCh))
	} else {
		b.WriteString("- Standard Reference Channel Match: None (not a standard fixed reference frequency like NOAA/ISS/AIS/ADS-B)\n")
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
		MismatchFlags: flags,
		PromptSummary: strings.TrimSpace(b.String()),
	}
}
