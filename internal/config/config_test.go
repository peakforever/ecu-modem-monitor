package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMobileWANEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")
	if err := os.WriteFile(path, []byte(`{"enable":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled {
		t.Fatal("Enabled = false, want true")
	}
	if cfg.PollIntervalSeconds != 20 {
		t.Fatalf("PollIntervalSeconds = %d, want 20", cfg.PollIntervalSeconds)
	}
	if cfg.CFUNResetAfter != 15 {
		t.Fatalf("CFUNResetAfter = %d, want 15", cfg.CFUNResetAfter)
	}
}

func TestLoadATDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")
	if err := os.WriteFile(path, []byte(`{"enable":true,"at_device":"/dev/ttyUSB2"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ATDevice != "/dev/ttyUSB2" {
		t.Fatalf("ATDevice = %q, want /dev/ttyUSB2", cfg.ATDevice)
	}
}

func TestStoreATDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")
	if err := os.WriteFile(path, []byte(`{"enable":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := StoreATDevice(path, "/dev/ttyUSB2"); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled {
		t.Fatal("Enabled = false, want true")
	}
	if cfg.ATDevice != "/dev/ttyUSB2" {
		t.Fatalf("ATDevice = %q, want /dev/ttyUSB2", cfg.ATDevice)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")
	if err := os.WriteFile(path, []byte(`{"enable":true,"mode":"qmi"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want unknown field error")
	}
}

func TestLoadRejectsOldEnabledField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")
	if err := os.WriteFile(path, []byte(`{"enabled":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want unknown field error for enabled")
	}
}

func TestLoadMissingFileDefaultsDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mobile-wan.json")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled {
		t.Fatal("Enabled = true, want false for missing config")
	}
}
