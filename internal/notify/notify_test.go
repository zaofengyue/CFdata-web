package notify

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"cfdata/internal/probe"
)

func TestExportResults(t *testing.T) {
	dir := t.TempDir()
	results := []probe.DetailResult{
		{
			IP:         "104.16.132.229",
			Port:       443,
			DataCenter: "SJC",
			Country:    "美国",
			LossRate:   0,
			MinMS:      80.2,
			AvgMS:      85.5,
			MaxMS:      91.0,
			JitterMS:   4.2,
			AvgSpeed:   18.4,
			PeakSpeed:  24.1,
		},
		{
			IP:         "2606:4700::1",
			Port:       443,
			DataCenter: "HKG",
			Country:    "香港",
			LossRate:   0,
			AvgMS:      42.0,
		},
	}

	art, err := ExportResults(dir, results, 2)
	if err != nil {
		t.Fatalf("ExportResults failed: %v", err)
	}
	if art.ExportCount != 2 {
		t.Fatalf("expected ExportCount=2, got %d", art.ExportCount)
	}
	if !strings.Contains(art.BestIPText, "104.16.132.229:443") || !strings.Contains(art.BestIPText, "[2606:4700::1]:443") {
		t.Fatalf("unexpected BestIPText: %q", art.BestIPText)
	}
	for _, p := range []string{art.BestIPPath, art.DetailPath, art.CSVPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected exported file %s to exist: %v", p, err)
		}
	}
}

func TestTruncateStrUTF8(t *testing.T) {
	s := "连接超时：无法握手到目标节点"
	got := truncateStr(s, 5)
	if !utf8.ValidString(got) {
		t.Fatalf("expected valid UTF-8, got %q", got)
	}
	if got != "连接超时：..." {
		t.Fatalf("unexpected truncated string: %q", got)
	}
}
