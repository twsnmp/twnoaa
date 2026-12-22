package decoder

import (
	"testing"
	"time"

	"twnoaa/pkg/dsp"
)

func TestTerrestrialAPRSMatchRule(t *testing.T) {
	d := NewTerrestrialAPRSDecoder()
	feat := dsp.SignalFeatures{
		CenterFreqHz: 144640000,
		OBW99Hz:      12000,
		EstimatedMod: "NFM",
		Tone1200SNR:  8.5,
		Tone2200SNR:  7.8,
	}
	score := d.MatchRule(feat)
	if score < 0.9 {
		t.Fatalf("expected high MatchRule score for 144.64 MHz NFM+Bell202, got %.2f", score)
	}

	offFeat := dsp.SignalFeatures{
		CenterFreqHz: 1090000000,
		OBW99Hz:      200000,
		EstimatedMod: "OOK",
	}
	if s := d.MatchRule(offFeat); s > 0.2 {
		t.Fatalf("expected low MatchRule score for ADS-B freq, got %.2f", s)
	}
}

func TestAPRSPacketToRecordPreservesLatLon(t *testing.T) {
	now := time.Now()
	pkt := &APRSPacket{
		Timestamp:   now,
		SourceCall:  "JM1YTR-10",
		DestCall:    "APRS",
		PayloadType: "position",
		HasLocation: true,
		Latitude:    36.0281,
		Longitude:   139.5332,
		Comment:     "iGate Test",
		RawPayload:  "!3601.69N/13931.99E#iGate Test",
		RawTNC:      "JM1YTR-10>APRS:!3601.69N/13931.99E#iGate Test",
	}
	rec := aprsPacketToRecord(pkt, 144640000)
	if rec.DecoderID != "aprs_terrestrial" || rec.OutputKind != "map" {
		t.Fatalf("unexpected metadata: %+v", rec)
	}
	if !rec.HasLoc || rec.Lat != 36.0281 || rec.Lon != 139.5332 {
		t.Fatalf("raw Lat/Lon not preserved: %+v", rec)
	}
	if rec.EntityID != "JM1YTR-10" {
		t.Fatalf("expected EntityID JM1YTR-10, got %s", rec.EntityID)
	}
}
