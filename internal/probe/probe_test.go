package probe

import (
	"context"
	"testing"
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
