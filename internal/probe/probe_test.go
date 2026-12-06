package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"cfdata/internal/ippool"
)

func TestIsTLSPort(t *testing.T) {
	for _, p := range []int{443, 2053, 2083, 2087, 2096, 8443} {
		if !IsTLSPort(p) {
			t.Fatalf("expected %d to be TLS port", p)
		}
	}
	for _, p := range []int{80, 8080, 8880} {
		if IsTLSPort(p) {
			t.Fatalf("expected %d to be non-TLS port", p)
		}
	}
}

func TestBuildDCSummary(t *testing.T) {
	hits := []ScanHit{
		{IP: "1.1.1.1", Port: 443, DataCenter: "SJC", Country: "美国", LatencyMS: 120},
		{IP: "1.1.1.2", Port: 443, DataCenter: "SJC", Country: "美国", LatencyMS: 90},
		{IP: "1.0.0.1", Port: 443, DataCenter: "HKG", Country: "香港", LatencyMS: 45},
	}
	summary := BuildDCSummary(hits)
	if len(summary) != 2 {
		t.Fatalf("expected 2 datacenters, got %d", len(summary))
	}
	if summary[0].DataCenter != "HKG" || summary[0].MinLatency != 45 {
		t.Fatalf("unexpected first datacenter summary: %+v", summary[0])
	}
	if summary[1].DataCenter != "SJC" || summary[1].IPCount != 2 || summary[1].MinLatency != 90 {
		t.Fatalf("unexpected second datacenter summary: %+v", summary[1])
	}
}

func TestPauseControllerCancel(t *testing.T) {
	pc := NewPauseController()
	pc.Pause()
	if !pc.IsPaused() {
		t.Fatal("expected controller to be paused")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pc.Resume()
	if pc.WaitIfPaused(ctx) {
		t.Fatal("expected WaitIfPaused to return false when ctx cancelled")
	}
}

func TestProbeTraceRejects403WithCFRay(t *testing.T) {
	srv403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.Header().Set("CF-RAY", "a659030b4871ea44-NRT")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("error code: 1034"))
	}))
	defer srv403.Close()

	host, portStr, _ := net.SplitHostPort(srv403.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)
	if _, ok := probeTrace(context.Background(), host, port, 2*time.Second, "example.com", map[string]ippool.Location{}); ok {
		t.Fatal("expected 403 response with CF-RAY (error 1034) to be rejected")
	}

	srv200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.Header().Set("CF-RAY", "a659030b4871ea44-NRT")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("fl=1f1\ncolo=NRT\n"))
	}))
	defer srv200.Close()

	host2, portStr2, _ := net.SplitHostPort(srv200.Listener.Addr().String())
	port2, _ := strconv.Atoi(portStr2)
	hit, ok := probeTrace(context.Background(), host2, port2, 2*time.Second, "example.com", map[string]ippool.Location{
		"NRT": {Iata: "NRT", City: "Tokyo", Cca2: "JP"},
	})
	if !ok || hit.DataCenter != "NRT" || hit.City != "Tokyo" {
		t.Fatalf("expected 200 NRT hit, got ok=%v hit=%+v", ok, hit)
	}
}
