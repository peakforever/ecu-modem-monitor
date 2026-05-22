package monitor

import (
	"testing"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
)

func TestStateMachineNext(t *testing.T) {
	m := NewStateMachine()

	tests := []struct {
		name         string
		snapshot     modem.Snapshot
		failureCount int
		want         State
	}{
		{
			name:     "disabled",
			snapshot: modem.Snapshot{Enabled: false},
			want:     StateDisabled,
		},
		{
			name:         "no modem",
			snapshot:     modem.Snapshot{Enabled: true},
			failureCount: 1,
			want:         StateNoModem,
		},
		{
			name:         "fault after reset threshold",
			snapshot:     modem.Snapshot{Enabled: true},
			failureCount: 15,
			want:         StateFault,
		},
		{
			name:     "no sim",
			snapshot: modem.Snapshot{Enabled: true, ModemPresent: true},
			want:     StateNoSIM,
		},
		{
			name:     "connected",
			snapshot: modem.Snapshot{Enabled: true, ModemPresent: true, SIMPresent: true, Connected: true},
			want:     StateConnected,
		},
		{
			name:     "connected before sim check",
			snapshot: modem.Snapshot{Enabled: true, ModemPresent: true, Connected: true},
			want:     StateConnected,
		},
		{
			name:     "connecting",
			snapshot: modem.Snapshot{Enabled: true, ModemPresent: true, SIMPresent: true},
			want:     StateConnecting,
		},
		{
			name:         "recovering",
			snapshot:     modem.Snapshot{Enabled: true, ModemPresent: true, SIMPresent: true},
			failureCount: 1,
			want:         StateRecovering,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := m.Next(tt.snapshot, tt.failureCount, config.Default().CFUNResetAfter)
			if got != tt.want {
				t.Fatalf("Next() = %s, want %s", got, tt.want)
			}
		})
	}
}
