package monitor

import "ecu-modem-monitor/internal/modem"

type State string

const (
	StateDisabled   State = "Disabled"
	StateNoModem    State = "NoModem"
	StateNoSIM      State = "NoSIM"
	StateConnecting State = "Connecting"
	StateConnected  State = "Connected"
	StateRecovering State = "Recovering"
	StateFault      State = "Fault"
)

type StateMachine struct{}

func NewStateMachine() *StateMachine {
	return &StateMachine{}
}

func (m *StateMachine) Next(snapshot modem.Snapshot, failureCount int, cfunResetAfter int) State {
	if !snapshot.Enabled {
		return StateDisabled
	}
	if !snapshot.ModemPresent {
		if failureCount >= cfunResetAfter {
			return StateFault
		}
		return StateNoModem
	}
	if snapshot.Connected {
		return StateConnected
	}
	if !snapshot.SIMPresent {
		return StateNoSIM
	}
	if failureCount > 0 {
		return StateRecovering
	}
	return StateConnecting
}
