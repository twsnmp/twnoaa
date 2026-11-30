package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/tmc/langchaingo/llms"

	"twnoaa/pkg/datastore"
)

// ScanAnalysisResult holds structured AI classification and detailed Markdown notes for a discovered signal.
type ScanAnalysisResult struct {
	Status     string `json:"status"`     // "known" | "unknown" | "noise"
	Label      string `json:"label"`      // Short Japanese or English label
	Confidence string `json:"confidence"` // "high" | "medium" | "low"
	AnalysisMD string `json:"analysis_md"`
}

// AnalyzeScanSignal analyzes a discovered RF signal using local Japanese frequency allocation data,
// physical signal metadata, and an optional narrowband waterfall spectrogram image.
// Note: No demodulated audio or decoded communication content is sent (Radio Act Art. 59 compliance).
func AnalyzeScanSignal(ctx context.Context, cfg datastore.Config, sig *datastore.ScanSignal, lang string) (*ScanAnalysisResult, error) {
	if sig == nil {
		return nil, fmt.Errorf("signal is nil")
	}
	model, err := initLLMModel(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize LLM client: %w", err)
	}

	match := LookupBand(sig.FreqHz, cfg.ScanRegion, cfg.ObserverLat, cfg.ObserverLon)

	var imgData []byte
	if sig.SpectrogramPath != "" {
		if data, err := os.ReadFile(sig.SpectrogramPath); err == nil {
			imgData = data
		}
	}

	hourlySummary := formatHourlyHits(sig.HourlyHits)
	weeklySummary := formatWeeklyHits(sig.WeeklyHourlyHits)
	isEN := strings.ToLower(lang) == "en"
	allocation := match.AllocationJA
	if isEN {
		allocation = match.AllocationEN
	}

	regionLabel := formatRegionLabel(match.Region)
	expectation := EvaluateSignalExpectations(sig, match, isEN)

	var systemPrompt string
	if isEN {
		systemPrompt = `You are an expert RF spectrum analyst specializing in international and regional frequency allocations (FCC, CEPT, MIC Japan, ITU-R) and RTL-SDR signal characterization.
You are given ONLY physical RF metadata (frequency, regional band allocation, estimated bandwidth, SNR, temporal activity, observer location, anomaly hints) and optionally a narrowband waterfall spectrogram image (±50 kHz).
Evaluate the signal strictly according to the frequency allocation plan of the observer's region (` + regionLabel + `).
Do NOT speculate about private communication contents.

CRITICAL CLASSIFICATION RUBRIC (be strict — do NOT default to "known" just because the frequency falls inside a broad allocation):
- "known": ONLY when you can identify a specific, concrete radio service or transmitter type (e.g., FM radio broadcast, ATC AM voice, AIS, NOAA APT, 920MHz LoRa, digital convenience radio), AND the observed bandwidth, spectral flatness, temporal pattern, and spectrogram match that service's physical profile with "high" or "medium" confidence.
- "unknown": When the signal falls in a broad allocation (e.g., Land Mobile, Amateur, ISM, Public Safety) OR has Physical/Temporal Anomaly Hints, and you CANNOT conclusively identify its specific source/modulation/purpose; OR when physical properties contradict the band (e.g., narrowband CW in a wideband TV/cellular band); OR when confidence is "low" or uncertain.
- "noise": Internal RTL-SDR spurious (oscillator/USB clock harmonics), local switching/EMI noise, or flat broadband non-communication interference (high spectral flatness).

Respond strictly in valid JSON with the following schema (no markdown code fence wrapper if possible):
{
  "status": "known" | "unknown" | "noise",
  "label": "Short descriptive tag in English (max 30 chars)",
  "confidence": "high" | "medium" | "low",
  "analysis_md": "Detailed English Markdown analysis covering: 1. Band & Allocation Match, 2. Physical & Spectrogram Characteristics, 3. Likely Source / Purpose, 4. Recommended Next Investigation Steps"
}`
	} else {
		systemPrompt = `あなたは各地域の周波数割当計画（日本・総務省MIC / 米国FCC / 欧州CEPT / ITU-R）およびRTL-SDRのスペクトル解析に精通した電波分析の専門家です。
電波法（秘密の保護）に配慮し、復調音声や通信内容は一切扱わず、物理メタデータ（中心周波数、地域の割当区分、推定帯域幅、SNR、出現時間帯、観測地、物理・時間整合性ヒント）および狭帯域ウォーターフォール画像（±50 kHz）のみから電波の目的・変調方式・種別を推定してください。
観測地の地域（` + regionLabel + `）の周波数割当計画に基づいて分析してください。

【重要：厳格な判定基準（単に割当帯域に収まっているだけで "known" にしないこと）】
- "known"（既知）: 具体的な無線システムや送信源（例: ワイドFM放送、航空管制AM、AIS、NOAA気象衛星、920MHz LoRa、デジタル簡易無線など）を具体的に特定でき、かつ実測の帯域幅・Flatness・出現時間パターン・スペクトログラムがその仕様と矛盾せず、確信度が "high" または "medium" の場合のみ。
- "unknown"（未知・要調査）: 割当区分（「陸上移動・業務無線」「アマチュア無線」「ISM」等）には該当しても具体的な送信源・変調・用途を断定できない場合、物理・時間パターンに不整合（例: 広帯域TV/携帯帯の中の狭帯域キャリア、間欠帯域での24時間連続波など）がある場合、または確信度が "low" /「〜の可能性がある」「特定困難」と留保せざるを得ない場合。
- "noise"（ノイズ・スプリアス）: RTL-SDR内部スプリアス（クロック高調波等）、周辺機器のスイッチングノイズ/EMI、またはFlatnessが高く非通信性と判断できる妨害波。

必ず以下のJSON形式のみで回答してください：
{
  "status": "known" | "unknown" | "noise",
  "label": "短い推定ラベル（例: 航空管制 AM / 920MHz LoRa / 未知の狭帯域キャリア）",
  "confidence": "high" | "medium" | "low",
  "analysis_md": "Markdown形式の詳細分析（1. 地域の周波数割当計画との照合、2. 帯域幅・時間パターン・スペクトログラム特徴、3. 推定される送信源・用途、4. 未知電波の場合の追加調査ポイント）"
}`
	}

	userPrompt := fmt.Sprintf(
		"Signal Metadata:\n- Frequency: %.4f MHz (%d Hz)\n- Band Plan Region: %s\n- Regional Band Allocation: %s (category: %s)\n- Estimated -6dB Bandwidth: %d Hz (%.1f kHz)\n- Spectral Flatness: %.3f (closer to 0 = sharp carrier/narrowband, closer to 1 = flat noise)\n- Max SNR: %.1f dB | Avg SNR: %.1f dB\n- Total Detections: %d\n- First Seen: %s\n- Last Seen: %s\n- Hourly Hit Pattern (00-23h): %s\n- Day-of-Week Hit Pattern: %s\n- Observer Location: %s (Lat %.4f, Lon %.4f)\n- Spectrogram Attached: %v\n%s",
		float64(sig.FreqHz)/1e6, sig.FreqHz,
		regionLabel,
		allocation, match.Category,
		sig.BandwidthHz, float64(sig.BandwidthHz)/1000.0,
		sig.Flatness,
		sig.MaxSNR, sig.AvgSNR,
		sig.HitCount,
		sig.FirstSeen.Format("2006-01-02 15:04:05"),
		sig.LastSeen.Format("2006-01-02 15:04:05"),
		hourlySummary,
		weeklySummary,
		cfg.ObserverCity, cfg.ObserverLat, cfg.ObserverLon,
		len(imgData) > 0,
		expectation.PromptSummary,
	)

	parts := []llms.ContentPart{
		llms.TextPart(userPrompt),
	}
	if len(imgData) > 0 {
		parts = append(parts, llms.BinaryPart("image/png", imgData))
	}

	messages := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, systemPrompt),
		{
			Role:  llms.ChatMessageTypeHuman,
			Parts: parts,
		},
	}

	resp, err := model.GenerateContent(ctx, messages, llms.WithMaxTokens(1500))
	if err != nil {
		return nil, fmt.Errorf("LLM generation failed: %w", err)
	}
	if len(resp.Choices) == 0 || strings.TrimSpace(resp.Choices[0].Content) == "" {
		return nil, fmt.Errorf("empty response from AI model")
	}

	raw := strings.TrimSpace(resp.Choices[0].Content)
	return parseScanAnalysisResponse(raw), nil
}

func parseScanAnalysisResponse(raw string) *ScanAnalysisResult {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.Index(cleaned, "\n"); idx != -1 {
			cleaned = cleaned[idx+1:]
		}
		if endIdx := strings.LastIndex(cleaned, "```"); endIdx != -1 {
			cleaned = cleaned[:endIdx]
		}
		cleaned = strings.TrimSpace(cleaned)
	}

	// Also attempt extracting first JSON object if surrounding prose exists
	if !strings.HasPrefix(cleaned, "{") {
		if s := strings.Index(cleaned, "{"); s != -1 {
			if e := strings.LastIndex(cleaned, "}"); e > s {
				cleaned = cleaned[s : e+1]
			}
		}
	}

	var res ScanAnalysisResult
	if err := json.Unmarshal([]byte(cleaned), &res); err == nil && res.Label != "" {
		switch strings.ToLower(res.Status) {
		case "known", "unknown", "noise":
			res.Status = strings.ToLower(res.Status)
		default:
			res.Status = "unknown"
		}
		switch strings.ToLower(res.Confidence) {
		case "high", "medium", "low":
			res.Confidence = strings.ToLower(res.Confidence)
		default:
			res.Confidence = "medium"
		}
		// Guardrail: low-confidence classifications must not be marked as "known"
		if res.Status == "known" && res.Confidence == "low" {
			res.Status = "unknown"
		}
		if res.AnalysisMD == "" {
			res.AnalysisMD = raw
		}
		return &res
	}

	return &ScanAnalysisResult{
		Status:     "unknown",
		Label:      "AI解析完了",
		Confidence: "low",
		AnalysisMD: raw,
	}
}

func formatHourlyHits(hits [24]int) string {
	var parts []string
	for h, count := range hits {
		if count > 0 {
			parts = append(parts, fmt.Sprintf("%02dh:%d", h, count))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func formatWeeklyHits(hits [7][24]int) string {
	dayNames := [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	var parts []string
	for d, hours := range hits {
		dayTotal := 0
		for _, c := range hours {
			dayTotal += c
		}
		if dayTotal > 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", dayNames[d], dayTotal))
		}
	}
	if len(parts) == 0 {
		return "not yet accumulated"
	}
	return strings.Join(parts, ", ")
}

func formatRegionLabel(region string) string {
	switch region {
	case "jp":
		return "Japan (MIC)"
	case "us":
		return "North/South America (US FCC / ITU Region 2)"
	case "eu":
		return "Europe/Africa (CEPT / ITU Region 1)"
	default:
		return "Asia-Pacific (ITU Region 3)"
	}
}
