package tracker

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type mockRoundTripper func(*http.Request) (*http.Response, error)

func (f mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestParseTLE(t *testing.T) {
	line1 := "1 25338U 98030A   26227.87321262  .00000085  00000+0  65761-4 0  9993"
	line2 := "2 25338  98.7183 286.3210 0011540  89.4120 270.8120 14.25983120421832"

	sat, err := parseTLE(line1, line2)
	if err != nil {
		t.Fatalf("Failed to parse TLE: %v", err)
	}

	if sat.EpochYear != 2026 {
		t.Errorf("Expected year 2026, got %d", sat.EpochYear)
	}

	ecef := sat.propagateECEF(time.Now())
	if ecef.X == 0 && ecef.Y == 0 && ecef.Z == 0 {
		t.Errorf("Propagated position is zero vector")
	}

	obs := NewObserver(35.6895, 139.6917, 0.05) // Tokyo
	look := obs.LookAngle(ecef)
	if look.Azimuth < 0 || look.Azimuth > 360 {
		t.Errorf("Azimuth out of bounds: %f", look.Azimuth)
	}
}

func TestTargetSatellitesList(t *testing.T) {
	if len(TargetSatellites) < 2 {
		t.Fatalf("Expected at least 2 target satellites, got %d", len(TargetSatellites))
	}
	if TargetSatellites[0].Name != "METEOR-M2 3" {
		t.Errorf("Expected METEOR-M2 3 first, got %s", TargetSatellites[0].Name)
	}
}

func TestFetchAndCalculateUpcomingPasses(t *testing.T) {
	start := time.Now()
	tr := NewTracker()

	// Observer: Tokyo (35.6895° N, 139.6917° E)
	passes, err := tr.GetUpcomingPasses(35.6895, 139.6917, 0.05, 24)
	if err != nil {
		t.Fatalf("GetUpcomingPasses returned error: %v", err)
	}

	elapsed := time.Since(start)
	t.Logf("Calculated %d passes in %v", len(passes), elapsed)
	for i, p := range passes {
		t.Logf("Pass #%d: %s | AOS: %s | LOS: %s | MaxElev: %.1f° | Azimuth: %.1f°",
			i+1, p.SatName, p.AOS.Format("2006-01-02 15:04:05"), p.LOS.Format("15:04:05"), p.MaxElev, p.MaxElevAz)
	}
}

func TestFetchTLEsPartialAndFullStatus(t *testing.T) {
	makeResp := func(status int, body string) *http.Response {
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}
	}

	client := &http.Client{
		Transport: mockRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/weather":
				return makeResp(http.StatusOK, strings.Join([]string{
					"METEOR-M2 3",
					FallbackTLEs["57166_1"],
					FallbackTLEs["57166_2"],
					"METEOR-M2 4",
					FallbackTLEs["59051_1"],
					FallbackTLEs["59051_2"],
				}, "\n")), nil
			case "/amateur":
				return makeResp(http.StatusOK, strings.Join([]string{
					"SONATE-2",
					FallbackTLEs["59112_1"],
					FallbackTLEs["59112_2"],
				}, "\n")), nil
			case "/stations":
				return makeResp(http.StatusOK, strings.Join([]string{
					"ISS (ZARYA)",
					FallbackTLEs["25544_1"],
					FallbackTLEs["25544_2"],
				}, "\n")), nil
			case "/fail":
				return makeResp(http.StatusInternalServerError, "boom"), nil
			default:
				return makeResp(http.StatusNotFound, "not found"), nil
			}
		}),
	}

	tr := &Tracker{tleMap: make(map[string]string)}
	for k, v := range FallbackTLEs {
		tr.tleMap[k] = v
	}

	// Initially stale because nothing fetched online yet.
	st := tr.GetTLEStatus()
	if !st.Stale || st.UsingOnline {
		t.Fatalf("Expected initial status stale & offline, got %+v", st)
	}

	// Partial failure: stations only should return an error and stay stale.
	err := tr.fetchTLEsFromURLs([]string{"https://example.test/fail", "https://example.test/stations"}, client)
	if err == nil {
		t.Fatalf("Expected error on partial TLE update")
	}
	st = tr.GetTLEStatus()
	if !st.Stale || !st.UsingOnline || st.UpdatedSats != 1 {
		t.Fatalf("Expected partial online stale status (1 updated), got %+v", st)
	}

	// Full success should clear error and mark fresh.
	err = tr.fetchTLEsFromURLs([]string{"https://example.test/weather", "https://example.test/amateur", "https://example.test/stations"}, client)
	if err != nil {
		t.Fatalf("Expected full TLE update to succeed, got %v", err)
	}
	st = tr.GetTLEStatus()
	if st.Stale || !st.UsingOnline || st.UpdatedSats != st.TotalSats || st.LastError != "" {
		t.Fatalf("Expected fresh full TLE status, got %+v", st)
	}
}
