package tileproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseOSMTilePath(t *testing.T) {
	tests := []struct {
		path string
		ok   bool
		z    int
		x    int
		y    int
	}{
		{"/api/tiles/osm/0/0/0.png", true, 0, 0, 0},
		{"/api/tiles/osm/8/227/100.png", true, 8, 227, 100},
		{"/api/tiles/osm/20/0/0.png", false, 0, 0, 0},
		{"/api/tiles/osm/1/2/0.png", false, 0, 0, 0},
		{"/api/tiles/osm/1/0/0.jpg", false, 0, 0, 0},
		{"/api/tiles/other/1/0/0.png", false, 0, 0, 0},
		{"/api/tiles/osm/1/0.png", false, 0, 0, 0},
	}

	for _, tc := range tests {
		z, x, y, ok := parseOSMTilePath(tc.path)
		if ok != tc.ok || z != tc.z || x != tc.x || y != tc.y {
			t.Errorf("parseOSMTilePath(%q) = (%d,%d,%d,%v), want (%d,%d,%d,%v)", tc.path, z, x, y, ok, tc.z, tc.x, tc.y, tc.ok)
		}
	}
}

func TestTileProxyCachesAndSetsUserAgent(t *testing.T) {
	var hits atomic.Int32
	var gotUA atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotUA.Store(r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("fake-png-data"))
	}))
	defer upstream.Close()

	proxy := newWithConfig(upstream.URL, "twnoaa/test", upstream.Client(), time.Minute, 16)

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/tiles/osm/5/28/12.png", nil)
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: got status %d, want 200", i, rec.Code)
		}
		if rec.Body.String() != "fake-png-data" {
			t.Fatalf("request %d: unexpected body %q", i, rec.Body.String())
		}
	}

	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit due to caching, got %d", hits.Load())
	}
	ua, _ := gotUA.Load().(string)
	if !strings.Contains(ua, "twnoaa/test") {
		t.Fatalf("unexpected User-Agent: %q", ua)
	}
}

func TestTileProxyRejectsInvalidMethod(t *testing.T) {
	proxy := New("v0.5.0")
	req := httptest.NewRequest(http.MethodPost, "/api/tiles/osm/0/0/0.png", nil)
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got status %d, want 405", rec.Code)
	}
}
