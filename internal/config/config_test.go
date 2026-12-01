package config

import (
	"path/filepath"
	"testing"
)

func TestManagerLifecycle(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	cfg := mgr.Get()
	if cfg.Port != 443 || cfg.TestRounds <= 0 {
		t.Fatalf("unexpected default config: %+v", cfg)
	}

	cfg.Port = 8443
	cfg.TGChannelID = "-1001234567890"
	if err := mgr.Update(cfg); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if err := mgr.SetGistID("abc123gist"); err != nil {
		t.Fatalf("SetGistID failed: %v", err)
	}

	reloaded, err := NewManager(dir)
	if err != nil {
		t.Fatalf("reload NewManager failed: %v", err)
	}
	got := reloaded.Get()
	if got.Port != 8443 || got.TGChannelID != "-1001234567890" || got.GistID != "abc123gist" {
		t.Fatalf("reloaded mismatch: %+v (file=%s)", got, filepath.Join(dir, "config.json"))
	}
}
