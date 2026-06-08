package monitor

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
	"ecu-modem-monitor/internal/recovery"
	"ecu-modem-monitor/internal/status"
)

type staticDetector struct {
	snapshot modem.Snapshot
}

type staticRecoverer struct {
	action string
	err    error
}

func (r staticRecoverer) Recover(ctx context.Context, input recovery.Input) (string, error) {
	return r.action, r.err
}

func (d staticDetector) Detect(ctx context.Context) (modem.Snapshot, error) {
	return d.snapshot, nil
}

func TestServiceReadOnlySkipsRecovery(t *testing.T) {
	cfg := config.Default()
	cfg.Enabled = true
	cfg.CFUNResetAfter = 2

	statusPath := filepath.Join(t.TempDir(), "status.json")
	service := NewService(
		cfg,
		staticDetector{snapshot: modem.Snapshot{
			Enabled:      true,
			ModemPresent: true,
			SIMPresent:   true,
			Connected:    false,
			CheckedAt:    time.Now().UTC(),
		}},
		recovery.NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil))),
		status.NewWriter(statusPath),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)
	service.SetReadOnly(true)

	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var record status.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.LastAction != recovery.ActionNone {
		t.Fatalf("LastAction = %q, want %q", record.LastAction, recovery.ActionNone)
	}
}

func TestServiceDoesNotIncrementFailureCountWhenRecoveryFails(t *testing.T) {
	cfg := config.Default()
	cfg.Enabled = true
	cfg.Mode = config.ModeECM
	cfg.CFUNResetAfter = 3

	statusPath := filepath.Join(t.TempDir(), "status.json")
	service := NewService(
		cfg,
		staticDetector{snapshot: modem.Snapshot{
			Enabled:        true,
			Mode:           config.ModeECM,
			ModemPresent:   true,
			SIMPresent:     true,
			SIMStatus:      "ready",
			ModemIP:        "10.1.2.3",
			Interface:      "",
			Connected:      false,
			DefaultRoute:   false,
			CheckedAt:      time.Now().UTC(),
			LocalIPAddress: "10.1.2.100",
		}},
		recovery.NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil))),
		status.NewWriter(statusPath),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)

	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var record status.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.FailureCount != 1 {
		t.Fatalf("FailureCount = %d, want 1 after one failed network check", record.FailureCount)
	}
	if record.LastAction != recovery.ActionRedial {
		t.Fatalf("LastAction = %q, want %q", record.LastAction, recovery.ActionRedial)
	}
}

func TestServiceStoresDetectedATDevice(t *testing.T) {
	cfg := config.Default()
	cfg.Enabled = true

	dir := t.TempDir()
	configPath := filepath.Join(dir, "mobile-wan.json")
	if err := os.WriteFile(configPath, []byte(`{"enable":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(dir, "status.json")
	service := NewService(
		cfg,
		staticDetector{snapshot: modem.Snapshot{
			Enabled:      true,
			ModemPresent: true,
			SIMPresent:   true,
			ATDevice:     "/dev/ttyUSB2",
			Connected:    true,
			CheckedAt:    time.Now().UTC(),
		}},
		recovery.NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil))),
		status.NewWriter(statusPath),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)
	service.SetConfigPath(configPath)

	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	stored, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ATDevice != "/dev/ttyUSB2" {
		t.Fatalf("stored ATDevice = %q, want /dev/ttyUSB2", stored.ATDevice)
	}
	if !stored.Enabled {
		t.Fatal("stored Enabled = false, want true")
	}
}

type sequenceDetector struct {
	snapshots []modem.Snapshot
	index     int
}

func (d *sequenceDetector) Detect(ctx context.Context) (modem.Snapshot, error) {
	if d.index >= len(d.snapshots) {
		return d.snapshots[len(d.snapshots)-1], nil
	}
	snapshot := d.snapshots[d.index]
	d.index++
	return snapshot, nil
}

func TestServiceClearsFaultCountsAfterCFUNReset(t *testing.T) {
	cfg := config.Default()
	cfg.Enabled = true
	cfg.Mode = config.ModeECM
	cfg.CFUNResetAfter = 2

	statusPath := filepath.Join(t.TempDir(), "status.json")
	detector := &sequenceDetector{
		snapshots: []modem.Snapshot{
			{
				Enabled:      true,
				Mode:         config.ModeECM,
				ModemPresent: true,
				SIMPresent:   true,
				SIMStatus:    "ready",
				ATDevice:     "/dev/ttyUSB1",
				FaultType:    modem.FaultTypeMobileNetwork,
				Connected:    false,
				CheckedAt:    time.Now().UTC(),
			},
			{
				Enabled:      true,
				Mode:         config.ModeECM,
				ModemPresent: true,
				SIMPresent:   true,
				SIMStatus:    "ready",
				ATDevice:     "/dev/ttyUSB1",
				FaultType:    modem.FaultTypeMobileNetwork,
				Connected:    false,
				CheckedAt:    time.Now().UTC(),
			},
		},
	}
	service := NewService(
		cfg,
		detector,
		recovery.NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil))),
		status.NewWriter(statusPath),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)

	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var record status.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.LastAction != recovery.ActionCFUNReset {
		t.Fatalf("LastAction = %q, want %q", record.LastAction, recovery.ActionCFUNReset)
	}
	if record.FailureCount != 0 {
		t.Fatalf("FailureCount = %d, want 0 after CFUN reset action", record.FailureCount)
	}
	if record.CFUNResetCount != 1 {
		t.Fatalf("CFUNResetCount = %d, want 1 after CFUN reset action", record.CFUNResetCount)
	}
}

func TestServiceNextPollIntervalBacksOffWithFailureCount(t *testing.T) {
	cfg := config.Default()
	cfg.PollInterval = 20 * time.Second
	service := NewService(
		cfg,
		staticDetector{},
		recovery.NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil))),
		status.NewWriter(filepath.Join(t.TempDir(), "status.json")),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)

	tests := []struct {
		failureCount int
		want         time.Duration
	}{
		{failureCount: 0, want: 20 * time.Second},
		{failureCount: 1, want: 40 * time.Second},
		{failureCount: 3, want: 80 * time.Second},
		{failureCount: 10, want: 220 * time.Second},
		{failureCount: 15, want: 320 * time.Second},
	}

	for _, tt := range tests {
		service.failureCount = tt.failureCount
		if got := service.nextPollInterval(); got != tt.want {
			t.Fatalf("nextPollInterval() with failureCount=%d = %s, want %s", tt.failureCount, got, tt.want)
		}
	}
}

func TestServiceVerifiesSuccessfulQMIDialImmediately(t *testing.T) {
	cfg := config.Default()
	cfg.Enabled = true
	detector := &sequenceDetector{snapshots: []modem.Snapshot{
		{
			Enabled: true, Mode: config.ModeQMI, ModemPresent: true, SIMPresent: true,
			SIMStatus: "ready", Interface: "wwan0", FaultType: modem.FaultTypeQMIDial,
		},
		{
			Enabled: true, Mode: config.ModeQMI, ModemPresent: true, SIMPresent: true,
			SIMStatus: "ready", Interface: "wwan0", Connected: true, DialStatus: "connected",
		},
	}}
	statusPath := filepath.Join(t.TempDir(), "status.json")
	service := NewService(
		cfg,
		detector,
		staticRecoverer{action: recovery.ActionQMIDial},
		status.NewWriter(statusPath),
		NewStateMachine(),
		slog.New(slog.NewTextHandler(os.Stderr, nil)),
	)

	if err := service.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var record status.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if record.State != string(StateConnected) || !record.Snapshot.Connected {
		t.Fatalf("record = %+v, want connected after immediate verification", record)
	}
	if record.FailureCount != 0 {
		t.Fatalf("FailureCount = %d, want 0", record.FailureCount)
	}
	if detector.index != 2 {
		t.Fatalf("Detect calls = %d, want 2", detector.index)
	}
}
