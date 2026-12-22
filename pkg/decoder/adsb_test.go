package decoder

import (
	"context"
	"encoding/hex"
	"math"
	"testing"
	"time"
)

func encodeADSBToIQ(msgs ...[14]byte) []complex64 {
	var out []complex64
	// Leading quiet padding
	for i := 0; i < 64; i++ {
		out = append(out, complex(0.01, 0.01))
	}
	for _, msg := range msgs {
		// 8 µs Mode-S preamble: pulses at 0, 2, 7, 9
		preamble := [16]float32{0.9, 0.01, 0.9, 0.01, 0.01, 0.01, 0.01, 0.9, 0.01, 0.9, 0.01, 0.01, 0.01, 0.01, 0.01, 0.01}
		for _, p := range preamble {
			out = append(out, complex(p, 0))
		}
		// 112-bit PPM encoding
		for bit := 0; bit < 112; bit++ {
			val := (msg[bit/8] >> (7 - (bit % 8))) & 1
			if val == 1 {
				out = append(out, complex(0.9, 0), complex(0.01, 0))
			} else {
				out = append(out, complex(0.01, 0), complex(0.9, 0))
			}
		}
		// Trailing quiet gap
		for i := 0; i < 64; i++ {
			out = append(out, complex(0.01, 0.01))
		}
	}
	return out
}

func makeSignedDF17(icao uint32, me [7]byte) [14]byte {
	var msg [14]byte
	msg[0] = 0x8D // DF=17, CA=5
	msg[1] = byte((icao >> 16) & 0xFF)
	msg[2] = byte((icao >> 8) & 0xFF)
	msg[3] = byte(icao & 0xFF)
	copy(msg[4:11], me[:])
	crc := ComputeModeSCRC24(msg[:])
	msg[11] = byte((crc >> 16) & 0xFF)
	msg[12] = byte((crc >> 8) & 0xFF)
	msg[13] = byte(crc & 0xFF)
	return msg
}

func TestADSBCRC24KnownFrame(t *testing.T) {
	// Standard ICAO test vector: KLM1023 (8D4840D6202CC371C32CE0576098)
	raw, err := hex.DecodeString("8D4840D6202CC371C32CE0576098")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyModeSCRC24(raw) {
		t.Fatalf("expected valid CRC-24 for known KLM1023 frame")
	}
	// Flip 1 bit and verify rejection
	raw[5] ^= 0x04
	if VerifyModeSCRC24(raw) {
		t.Fatalf("expected CRC-24 failure after 1-bit flip")
	}
}

func TestADSBProbeAndDecodeCallsign(t *testing.T) {
	raw, _ := hex.DecodeString("8D4840D6202CC371C32CE0576098")
	var msg [14]byte
	copy(msg[:], raw)
	iq := encodeADSBToIQ(msg)

	dec := NewADSBDecoder()
	conf := dec.Probe(context.Background(), iq)
	if conf < 0.9 {
		t.Fatalf("expected Probe confidence >= 0.9, got %.2f", conf)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iqCh := make(chan []complex64, 1)
	outCh := make(chan DecodedRecord, 4)
	iqCh <- iq
	close(iqCh)

	if err := dec.Decode(ctx, iqCh, outCh); err != nil {
		t.Fatalf("Decode returned error: %v", err)
	}
	close(outCh)

	var recs []DecodedRecord
	for r := range outCh {
		recs = append(recs, r)
	}
	if len(recs) != 1 {
		t.Fatalf("expected 1 decoded record, got %d", len(recs))
	}
	if recs[0].EntityID != "4840D6" {
		t.Fatalf("expected ICAO24 4840D6, got %s", recs[0].EntityID)
	}
	if cs, _ := recs[0].Payload["callsign"].(string); cs != "KLM1023" {
		t.Fatalf("expected callsign KLM1023, got %q", cs)
	}
}

func TestADSBDecodeAirbornePositionCPR(t *testing.T) {
	// Standard ICAO CPR even & odd pair (38,000 ft near 52.25720, 3.91937)
	evenRaw, _ := hex.DecodeString("8D40621D58C382D690C8AC2863A7")
	oddRaw, _ := hex.DecodeString("8D40621D58C386435CC412692AD6")
	var evenMsg, oddMsg [14]byte
	copy(evenMsg[:], evenRaw)
	copy(oddMsg[:], oddRaw)

	if !VerifyModeSCRC24(evenMsg[:]) || !VerifyModeSCRC24(oddMsg[:]) {
		t.Fatalf("expected valid CRC-24 on ICAO CPR reference frames")
	}

	dec := NewADSBDecoder()
	now := time.Now()
	_, ok1 := dec.processFrame(evenMsg, now)
	if !ok1 {
		t.Fatalf("expected even position frame processed")
	}
	rec, ok2 := dec.processFrame(oddMsg, now.Add(time.Second))
	if !ok2 || !rec.HasLoc {
		t.Fatalf("expected odd frame to resolve CPR position, got ok=%v rec=%+v", ok2, rec)
	}
	// Odd frame position is ~1.5 km NE of the even frame (52.25720, 3.91937)
	if math.Abs(rec.Lat-52.26578) > 0.01 || math.Abs(rec.Lon-3.93891) > 0.01 {
		t.Fatalf("unexpected CPR odd position: (%.5f, %.5f)", rec.Lat, rec.Lon)
	}
	if rec.AltitudeM <= 11000 || rec.AltitudeM >= 12000 {
		t.Fatalf("expected altitude ~11582m (38000ft), got %.1fm", rec.AltitudeM)
	}
}

func TestADSBSyntheticEvenOddIQ(t *testing.T) {
	// Construct a synthetic valid DF17 frame with CRC-24 via makeSignedDF17
	me := [7]byte{0x20, 0x05, 0x80, 0x31, 0xC8, 0x20, 0x00}
	msg := makeSignedDF17(0x86E1A2, me)
	iq := encodeADSBToIQ(msg)

	dec := NewADSBDecoder()
	conf := dec.Probe(context.Background(), iq)
	if conf < 0.9 {
		t.Fatalf("expected synthetic DF17 Probe >= 0.9, got %.2f", conf)
	}
}
