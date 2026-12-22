package decoder

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"twnoaa/pkg/dsp"
	"twnoaa/pkg/logger"
)

const (
	adsbFreqHz       = 1090000000
	adsbSampleRateHz = 2000000 // 2.0 MSPS = exact 1 sample per 0.5 µs Mode-S chip
	adsbPreambleLen  = 16      // 8 µs
	adsbLongMsgBits  = 112     // 112 µs (DF17 / DF18 Extended Squitter)
	adsbTotalSamples = adsbPreambleLen + adsbLongMsgBits*2
	adsbCRC24Poly    = uint32(0xFFF409)
	adsbCallCharset  = "#ABCDEFGHIJKLMNOPQRSTUVWXYZ##### ###############0123456789######"
)

type cprFix struct {
	latCPR int
	lonCPR int
	ts     time.Time
}

type adsbTrack struct {
	icao      string
	callsign  string
	altM      float64
	hasAlt    bool
	even      *cprFix
	odd       *cprFix
	lastLat   float64
	lastLon   float64
	hasLoc    bool
	updatedAt time.Time
}

// ADSBDecoder is a pure-Go 1090 MHz Mode-S Extended Squitter (DF17/DF18) decoder.
// It performs 8 µs PPM preamble detection, 24-bit CRC validation, callsign decoding,
// barometric/GNSS altitude decoding, and even/odd CPR global position decoding.
type ADSBDecoder struct {
	mu     sync.Mutex
	tracks map[string]*adsbTrack
}

// NewADSBDecoder creates a new pure-Go ADS-B decoder.
func NewADSBDecoder() *ADSBDecoder {
	return &ADSBDecoder{
		tracks: make(map[string]*adsbTrack),
	}
}

func (d *ADSBDecoder) ID() string                 { return "adsb" }
func (d *ADSBDecoder) DisplayName() string        { return "ADS-B (1090 MHz Mode-S)" }
func (d *ADSBDecoder) TargetFreqsHz() []int       { return []int{adsbFreqHz} }
func (d *ADSBDecoder) PreferredSampleRateHz() int { return adsbSampleRateHz }
func (d *ADSBDecoder) OutputKind() string         { return "map" }

func (d *ADSBDecoder) MatchRule(f dsp.SignalFeatures) float64 {
	diff := f.CenterFreqHz - adsbFreqHz
	if diff < 0 {
		diff = -diff
	}
	score := 0.0
	if diff <= 300000 {
		score += 0.65
	}
	if f.EstimatedMod == "OOK" {
		score += 0.25
	}
	if f.DutyCycle > 0 && f.DutyCycle < 0.5 && f.AmpKurtosis > 3.5 {
		score += 0.15
	}
	if score > 1.0 {
		score = 1.0
	}
	return math.Round(score*100) / 100
}

// Probe scans a short 2.0 MSPS I/Q buffer for valid CRC-24 Mode-S DF17/DF18 frames.
func (d *ADSBDecoder) Probe(ctx context.Context, iq []complex64) float64 {
	if len(iq) < adsbTotalSamples || ctx.Err() != nil {
		return 0
	}
	frames, preambles := extractADSBFrames(iq)
	if len(frames) > 0 {
		return 0.95
	}
	if preambles >= 3 {
		return 0.35
	}
	return 0.0
}

// Decode processes streaming 2.0 MSPS I/Q chunks into unified DecodedRecord items.
func (d *ADSBDecoder) Decode(ctx context.Context, iq <-chan []complex64, out chan<- DecodedRecord) error {
	var tail []complex64
	var totalPreambles, totalFrames int64
	lastLog := time.Now()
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
			buf := chunk
			if len(tail) > 0 {
				buf = make([]complex64, len(tail)+len(chunk))
				copy(buf, tail)
				copy(buf[len(tail):], chunk)
			}
			frames, preambles := extractADSBFrames(buf)
			totalPreambles += int64(preambles)
			totalFrames += int64(len(frames))
			if time.Since(lastLog) >= 5*time.Second {
				logger.Infof("ADSB", "stats: preambles=%d crc_ok=%d", totalPreambles, totalFrames)
				totalPreambles, totalFrames = 0, 0
				lastLog = time.Now()
			}
			now := time.Now()
			for _, f := range frames {
				if rec, ok := d.processFrame(f, now); ok {
					select {
					case out <- rec:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
			}
			// Preserve overlap for frames straddling chunk boundaries
			keep := adsbTotalSamples
			if len(buf) < keep {
				keep = len(buf)
			}
			tail = make([]complex64, keep)
			copy(tail, buf[len(buf)-keep:])
		}
	}
}

// extractADSBFrames computes magnitude envelope, finds Mode-S 8 µs preambles, slices 112-bit PPM,
// and returns CRC-24 verified DF17/DF18 14-byte messages.
func extractADSBFrames(iq []complex64) (frames [][14]byte, preambleHits int) {
	n := len(iq)
	if n < adsbTotalSamples {
		return nil, 0
	}
	mag := make([]float64, n)
	for i, c := range iq {
		re, im := float64(real(c)), float64(imag(c))
		mag[i] = math.Sqrt(re*re + im*im)
	}

	limit := n - adsbTotalSamples
	for i := 0; i <= limit; i++ {
		// Preamble pulses at indices 0, 2, 7, 9; quiet at 1, 3, 4, 5, 6, 8, 10..15
		high := mag[i] + mag[i+2] + mag[i+7] + mag[i+9]
		if high < 0.08 {
			continue
		}
		if !(mag[i] > mag[i+1] && mag[i+2] > mag[i+3] && mag[i+7] > mag[i+6] && mag[i+9] > mag[i+8]) {
			continue
		}
		highAvg := high / 4.0
		// Check quiet zone (indices 4, 5, 11, 12, 13, 14)
		quietAvg := (mag[i+4] + mag[i+5] + mag[i+11] + mag[i+12] + mag[i+13] + mag[i+14]) / 6.0
		if highAvg < quietAvg*2.2 || mag[i+10] > highAvg*0.67 {
			continue
		}
		preambleHits++

		var msg [14]byte
		validPPM := true
		for bit := 0; bit < adsbLongMsgBits; bit++ {
			a := mag[i+adsbPreambleLen+bit*2]
			b := mag[i+adsbPreambleLen+bit*2+1]
			if a == b {
				validPPM = false
				break
			}
			if a > b {
				msg[bit/8] |= 1 << (7 - (bit % 8))
			}
		}
		if !validPPM {
			continue
		}

		df := (msg[0] >> 3) & 0x1F
		if df != 17 && df != 18 {
			continue
		}
		if !VerifyModeSCRC24(msg[:]) {
			continue
		}
		frames = append(frames, msg)
		i += adsbTotalSamples - 1 // advance past decoded message
	}
	return frames, preambleHits
}

// ComputeModeSCRC24 computes the 24-bit Mode-S CRC remainder over the first len(msg)-3 bytes.
func ComputeModeSCRC24(msg []byte) uint32 {
	if len(msg) < 4 {
		return 0
	}
	dataLen := len(msg) - 3
	var crc uint32
	for i := 0; i < dataLen; i++ {
		crc ^= uint32(msg[i]) << 16
		for b := 0; b < 8; b++ {
			if (crc & 0x800000) != 0 {
				crc = ((crc << 1) ^ adsbCRC24Poly) & 0xFFFFFF
			} else {
				crc = (crc << 1) & 0xFFFFFF
			}
		}
	}
	return crc
}

// VerifyModeSCRC24 verifies that the trailing 3 bytes match the computed Mode-S CRC-24.
func VerifyModeSCRC24(msg []byte) bool {
	if len(msg) < 4 {
		return false
	}
	expected := uint32(msg[len(msg)-3])<<16 | uint32(msg[len(msg)-2])<<8 | uint32(msg[len(msg)-1])
	return ComputeModeSCRC24(msg) == expected
}

func (d *ADSBDecoder) processFrame(msg [14]byte, now time.Time) (DecodedRecord, bool) {
	icao := fmt.Sprintf("%02X%02X%02X", msg[1], msg[2], msg[3])
	me := msg[4:11]
	tc := (me[0] >> 3) & 0x1F

	d.mu.Lock()
	defer d.mu.Unlock()

	tr, ok := d.tracks[icao]
	if !ok {
		tr = &adsbTrack{icao: icao}
		d.tracks[icao] = tr
	}
	tr.updatedAt = now

	msgType := "unknown"
	switch {
	case tc >= 1 && tc <= 4:
		msgType = "identification"
		tr.callsign = decodeADSBCallsign(me)
	case (tc >= 9 && tc <= 18) || (tc >= 20 && tc <= 22):
		msgType = "airborne_position"
		if altFt, okAlt := decodeADSBAltitudeFt(me); okAlt {
			tr.altM = math.Round(float64(altFt)*0.3048*10) / 10
			tr.hasAlt = true
		}
		oddFlag := (me[2] & 0x04) != 0
		latCPR := int((uint32(me[2]&0x03) << 15) | (uint32(me[3]) << 7) | (uint32(me[4]) >> 1))
		lonCPR := int((uint32(me[4]&0x01) << 16) | (uint32(me[5]) << 8) | uint32(me[6]))
		fix := &cprFix{latCPR: latCPR, lonCPR: lonCPR, ts: now}
		if oddFlag {
			tr.odd = fix
		} else {
			tr.even = fix
		}
		if tr.even != nil && tr.odd != nil && tr.even.ts.Sub(tr.odd.ts).Abs() <= 15*time.Second {
			if lat, lon, okPos := decodeCPRGlobal(tr.even.latCPR, tr.even.lonCPR, tr.odd.latCPR, tr.odd.lonCPR, oddFlag); okPos {
				tr.lastLat = lat
				tr.lastLon = lon
				tr.hasLoc = true
			}
		}
	default:
		return DecodedRecord{}, false
	}

	label := tr.icao
	if tr.callsign != "" {
		label = tr.callsign
	}
	summary := label
	if tr.hasAlt {
		fl := int(math.Round(tr.altM / 0.3048 / 100.0))
		summary += fmt.Sprintf(" FL%03d", fl)
	}
	if tr.hasLoc {
		summary += fmt.Sprintf(" (%.4f, %.4f)", tr.lastLat, tr.lastLon)
	}

	payload := map[string]any{
		"icao24":    icao,
		"callsign":  tr.callsign,
		"type_code": tc,
		"msg_type":  msgType,
		"raw_hex":   strings.ToUpper(hex.EncodeToString(msg[:])),
	}
	if tr.hasAlt {
		payload["altitude_ft"] = int(math.Round(tr.altM / 0.3048))
		payload["altitude_m"] = tr.altM
	}

	return DecodedRecord{
		ID:         fmt.Sprintf("%s_%s_%s", now.UTC().Format("20060102T150405.000000000Z"), "adsb", icao),
		Timestamp:  now,
		DecoderID:  "adsb",
		FreqHz:     adsbFreqHz,
		EntityID:   icao,
		HasLoc:     tr.hasLoc,
		Lat:        tr.lastLat,
		Lon:        tr.lastLon,
		AltitudeM:  tr.altM,
		Summary:    summary,
		OutputKind: "map",
		Payload:    payload,
	}, true
}

func decodeADSBCallsign(me []byte) string {
	var chars [8]uint8
	chars[0] = (me[1] >> 2) & 0x3F
	chars[1] = ((me[1] & 0x03) << 4) | ((me[2] >> 4) & 0x0F)
	chars[2] = ((me[2] & 0x0F) << 2) | ((me[3] >> 6) & 0x03)
	chars[3] = me[3] & 0x3F
	chars[4] = (me[4] >> 2) & 0x3F
	chars[5] = ((me[4] & 0x03) << 4) | ((me[5] >> 4) & 0x0F)
	chars[6] = ((me[5] & 0x0F) << 2) | ((me[6] >> 6) & 0x03)
	chars[7] = me[6] & 0x3F

	var sb strings.Builder
	for _, c := range chars {
		if int(c) < len(adsbCallCharset) {
			sb.WriteByte(adsbCallCharset[c])
		}
	}
	return strings.TrimSpace(strings.ReplaceAll(sb.String(), "#", ""))
}

func decodeADSBAltitudeFt(me []byte) (int, bool) {
	ac := (uint16(me[1]) << 4) | (uint16(me[2]) >> 4)
	if ac == 0 {
		return 0, false
	}
	qBit := (ac & 0x10) != 0
	if qBit {
		// 25 ft increment
		n := ((ac & 0x0FE0) >> 1) | (ac & 0x000F)
		return int(n)*25 - 1000, true
	}
	return 0, false
}

// decodeCPRGlobal computes global WGS84 lat/lon from an even/odd CPR frame pair.
func decodeCPRGlobal(latEven, lonEven, latOdd, lonOdd int, recentOdd bool) (lat, lon float64, ok bool) {
	const (
		dLat0 = 360.0 / 60.0
		dLat1 = 360.0 / 59.0
		scale = 131072.0 // 2^17
	)
	fLat0 := float64(latEven) / scale
	fLon0 := float64(lonEven) / scale
	fLat1 := float64(latOdd) / scale
	fLon1 := float64(lonOdd) / scale

	j := math.Floor(59.0*fLat0 - 60.0*fLat1 + 0.5)
	rlat0 := dLat0 * (cprMod(j, 60) + fLat0)
	rlat1 := dLat1 * (cprMod(j, 59) + fLat1)
	if rlat0 >= 270 {
		rlat0 -= 360
	}
	if rlat1 >= 270 {
		rlat1 -= 360
	}
	nl0 := cprNL(rlat0)
	nl1 := cprNL(rlat1)
	if nl0 != nl1 {
		return 0, 0, false
	}

	var rlon float64
	if !recentOdd {
		lat = rlat0
		n := math.Max(float64(nl0), 1.0)
		m := math.Floor(fLon0*(float64(nl0)-1.0) - fLon1*float64(nl0) + 0.5)
		rlon = (360.0 / n) * (cprMod(m, n) + fLon0)
	} else {
		lat = rlat1
		n := math.Max(float64(nl1-1), 1.0)
		m := math.Floor(fLon0*(float64(nl1)-1.0) - fLon1*float64(nl1) + 0.5)
		rlon = (360.0 / n) * (cprMod(m, n) + fLon1)
	}
	if rlon >= 180 {
		rlon -= 360
	}
	if lat < -90 || lat > 90 || rlon < -180 || rlon > 180 {
		return 0, 0, false
	}
	return math.Round(lat*100000) / 100000, math.Round(lonNormalize(rlon)*100000) / 100000, true
}

func lonNormalize(lon float64) float64 {
	if lon > 180 {
		lon -= 360
	}
	if lon < -180 {
		lon += 360
	}
	return lon
}

func cprMod(a, b float64) float64 {
	r := math.Mod(a, b)
	if r < 0 {
		r += b
	}
	return r
}

func cprNL(lat float64) int {
	alat := math.Abs(lat)
	if alat == 0 {
		return 59
	}
	if alat == 87 {
		return 2
	}
	if alat > 87 {
		return 1
	}
	const nz = 15.0
	num := 1.0 - math.Cos(math.Pi/(2.0*nz))
	den := math.Cos(math.Pi*alat/180.0)
	den = den * den
	if den <= 1e-12 {
		return 1
	}
	val := 1.0 - num/den
	if val < -1 {
		return 1
	}
	if val > 1 {
		return 59
	}
	nl := int(math.Floor(2.0 * math.Pi / math.Acos(val)))
	if nl < 1 {
		return 1
	}
	if nl > 59 {
		return 59
	}
	return nl
}
