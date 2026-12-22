package decoder

import (
	"context"
	"fmt"
	"math"
	"time"

	"twnoaa/pkg/dsp"
)

const (
	terrestrialAPRSSampleRate = 2080000
	terrestrialAPRSAudioRate  = 20800
)

// TerrestrialAPRSDecoder wraps the existing ISS APRSDecoder (Bell 202 AFSK1200 + AX.25 CRC-16)
// for terrestrial VHF APRS packet reception (144.64 / 144.66 MHz JP, 144.39 MHz US, 144.80 MHz EU).
type TerrestrialAPRSDecoder struct{}

// NewTerrestrialAPRSDecoder creates a new terrestrial APRS plugin decoder.
func NewTerrestrialAPRSDecoder() *TerrestrialAPRSDecoder {
	return &TerrestrialAPRSDecoder{}
}

func (d *TerrestrialAPRSDecoder) ID() string          { return "aprs_terrestrial" }
func (d *TerrestrialAPRSDecoder) DisplayName() string { return "APRS (144 MHz AFSK1200)" }
func (d *TerrestrialAPRSDecoder) TargetFreqsHz() []int {
	return []int{144640000, 144660000, 144390000, 144800000}
}
func (d *TerrestrialAPRSDecoder) PreferredSampleRateHz() int { return terrestrialAPRSSampleRate }
func (d *TerrestrialAPRSDecoder) OutputKind() string         { return "map" }

func (d *TerrestrialAPRSDecoder) MatchRule(f dsp.SignalFeatures) float64 {
	// Check known terrestrial APRS frequencies (±25 kHz)
	freqMatched := false
	for _, tf := range d.TargetFreqsHz() {
		diff := f.CenterFreqHz - tf
		if diff < 0 {
			diff = -diff
		}
		if diff <= 25000 {
			freqMatched = true
			break
		}
	}

	score := 0.0
	if freqMatched {
		score += 0.55
	}
	if f.EstimatedMod == "NFM" || f.EstimatedMod == "2FSK" {
		score += 0.20
	}
	if f.OBW99Hz >= 3000 && f.OBW99Hz <= 28000 {
		score += 0.10
	}
	if f.Tone1200SNR >= 5.0 && f.Tone2200SNR >= 5.0 {
		score += 0.25
	}
	if score > 1.0 {
		score = 1.0
	}
	return math.Round(score*100) / 100
}

// Probe demodulates a short I/Q buffer with the existing NBFM + APRS decoder and returns verification confidence.
func (d *TerrestrialAPRSDecoder) Probe(ctx context.Context, iq []complex64) float64 {
	if len(iq) < 4096 {
		return 0
	}
	if ctx.Err() != nil {
		return 0
	}
	dspProc := dsp.NewDSP(terrestrialAPRSSampleRate, terrestrialAPRSAudioRate)
	dspProc.SetNarrowband(true)
	dspProc.SetNarrowbandShift(0)

	aprs := NewAPRSDecoder(terrestrialAPRSAudioRate)
	c128 := dsp.Complex64ToComplex128(iq)
	audio := dspProc.DemodulateFM(c128)
	pkts := aprs.DecodeSamples(audio)
	if len(pkts) > 0 {
		return 0.95
	}

	// Fallback: check Bell 202 tone presence in the demodulated audio
	feat := dsp.ExtractSignalFeatures(iq, terrestrialAPRSSampleRate, 144640000, 0)
	if feat.Tone1200SNR >= 6.0 && feat.Tone2200SNR >= 6.0 {
		return 0.55
	}
	return 0.0
}

// Decode continuously demodulates streaming I/Q chunks into unified DecodedRecord items.
func (d *TerrestrialAPRSDecoder) Decode(ctx context.Context, iq <-chan []complex64, out chan<- DecodedRecord) error {
	dspProc := dsp.NewDSP(terrestrialAPRSSampleRate, terrestrialAPRSAudioRate)
	dspProc.SetNarrowband(true)
	dspProc.SetNarrowbandShift(0)

	aprs := NewAPRSDecoder(terrestrialAPRSAudioRate)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case chunk, ok := <-iq:
			if !ok {
				return nil
			}
			if len(chunk) == 0 {
				continue
			}
			audio := dspProc.DemodulateFM(dsp.Complex64ToComplex128(chunk))
			pkts := aprs.DecodeSamples(audio)
			for _, p := range pkts {
				rec := aprsPacketToRecord(p, 144640000)
				select {
				case out <- rec:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
}

// aprsPacketToRecord converts an APRSPacket to the unified DecodedRecord with raw Lat/Lon preserved.
func aprsPacketToRecord(p *APRSPacket, freqHz int) DecodedRecord {
	ts := p.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	summary := fmt.Sprintf("%s > %s: %s", p.SourceCall, p.DestCall, p.RawPayload)
	if p.HasLocation {
		summary = fmt.Sprintf("%s (%.4f, %.4f) %s", p.SourceCall, p.Latitude, p.Longitude, p.Comment)
	}
	if len(summary) > 120 {
		summary = summary[:117] + "..."
	}

	payload := map[string]any{
		"source_call":  p.SourceCall,
		"dest_call":    p.DestCall,
		"path":         p.Path,
		"path_display": p.PathDisplay,
		"payload_type": p.PayloadType,
		"comment":      p.Comment,
		"message":      p.Message,
		"raw_payload":  p.RawPayload,
		"raw_tnc":      p.RawTNC,
		"rssi":         p.RSSI,
	}

	return DecodedRecord{
		ID:         fmt.Sprintf("%s_%s_%s", ts.UTC().Format("20060102T150405.000000000Z"), "aprs_terrestrial", p.SourceCall),
		Timestamp:  ts,
		DecoderID:  "aprs_terrestrial",
		FreqHz:     freqHz,
		EntityID:   p.SourceCall,
		HasLoc:     p.HasLocation,
		Lat:        p.Latitude,
		Lon:        p.Longitude,
		Summary:    summary,
		OutputKind: "map",
		Payload:    payload,
	}
}
