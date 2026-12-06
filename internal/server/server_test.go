package server

import (
	"embed"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cfdata/internal/config"
	"cfdata/internal/probe"
)

func TestCheckSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"no origin header", "127.0.0.1:8080", "", true},
		{"matching origin", "127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"cross origin", "127.0.0.1:8080", "http://evil.example.com", false},
		{"different port", "127.0.0.1:8080", "http://127.0.0.1:9999", false},
		{"malformed origin", "127.0.0.1:8080", "://bad", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/ws", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := checkSameOrigin(req); got != tc.want {
				t.Fatalf("checkSameOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfigPostSecurityGuards(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(embed.FS{}, dir, cfgMgr)
	h := srv.Handler()

	// 1. Cross-origin POST must be rejected with 403
	reqCross := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"port":8443}`))
	reqCross.Host = "127.0.0.1:8080"
	reqCross.Header.Set("Origin", "https://evil.example.com")
	reqCross.Header.Set("Content-Type", "application/json")
	recCross := httptest.NewRecorder()
	h.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", recCross.Code)
	}

	// 2. Non-JSON Content-Type must be rejected with 415
	reqText := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"port":8443}`))
	reqText.Host = "127.0.0.1:8080"
	reqText.Header.Set("Content-Type", "text/plain")
	recText := httptest.NewRecorder()
	h.ServeHTTP(recText, reqText)
	if recText.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST, got %d", recText.Code)
	}

	// 3. Same-origin JSON POST succeeds
	reqOK := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(`{"port":8443}`))
	reqOK.Host = "127.0.0.1:8080"
	reqOK.Header.Set("Origin", "http://127.0.0.1:8080")
	reqOK.Header.Set("Content-Type", "application/json")
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid JSON POST, got %d (%s)", recOK.Code, recOK.Body.String())
	}
}

func TestExportDownloadRespectsAutoExportFalse(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	cfg := cfgMgr.Get()
	cfg.AutoExport = false
	if err := cfgMgr.Update(cfg); err != nil {
		t.Fatalf("Update failed: %v", err)
	}

	srv := New(embed.FS{}, dir, cfgMgr)
	srv.resMu.Lock()
	srv.detailResults = []probe.DetailResult{
		{IP: "104.16.132.229", Port: 443, DataCenter: "SJC", AvgMS: 90.0},
	}
	srv.resMu.Unlock()

	req := httptest.NewRequest(http.MethodGet, "/api/export/best_ip.txt", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "104.16.132.229:443") {
		t.Fatalf("unexpected export body: %q", rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "best_ip.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected best_ip.txt not to be written when AutoExport is false")
	}
}

func TestPersistAndReloadLastResults(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	srv1 := New(embed.FS{}, dir, cfgMgr)
	want := []probe.DetailResult{
		{IP: "104.16.132.229", Port: 443, DataCenter: "SJC", AvgMS: 88.5, AvgSpeed: 12.34, SpeedText: "12.34 MB/s"},
	}
	srv1.saveDetailResults(want)

	srv2 := New(embed.FS{}, dir, cfgMgr)
	srv2.resMu.RLock()
	got := append([]probe.DetailResult(nil), srv2.detailResults...)
	srv2.resMu.RUnlock()

	if len(got) != 1 || got[0].IP != want[0].IP || got[0].AvgSpeed != want[0].AvgSpeed {
		t.Fatalf("reloaded detailResults mismatch: got %+v, want %+v", got, want)
	}
}

func TestFilterHitsByColoSeparators(t *testing.T) {
	srv := &Server{}
	hits := []probe.ScanHit{
		{IP: "1.1.1.1", DataCenter: "HKG"},
		{IP: "1.1.1.2", DataCenter: "NRT"},
		{IP: "1.1.1.3", DataCenter: "SJC"},
	}
	got := srv.filterHitsByColo(hits, "hkg， nrt；SJC")
	if len(got) != 3 {
		t.Fatalf("expected 3 hits with mixed separators, got %d", len(got))
	}
	none := srv.filterHitsByColo(hits, "SEA")
	if len(none) != 0 {
		t.Fatalf("expected 0 hits for SEA, got %d", len(none))
	}
	excl := srv.filterHitsByColo(hits, "!hkg")
	if len(excl) != 2 || excl[0].DataCenter != "NRT" || excl[1].DataCenter != "SJC" {
		t.Fatalf("expected NRT and SJC when excluding !hkg, got %+v", excl)
	}
	exclDash := srv.filterHitsByColo(hits, "-HKG,-SJC")
	if len(exclDash) != 1 || exclDash[0].DataCenter != "NRT" {
		t.Fatalf("expected only NRT when excluding -HKG,-SJC, got %+v", exclDash)
	}
}
