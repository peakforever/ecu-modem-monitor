package recovery

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
)

type fakeATProber struct {
	commands []string
}

func TestWriteFaultUsesStructuredLogger(t *testing.T) {
	var logOutput bytes.Buffer
	engine := NewEngine(config.Default(), slog.New(slog.NewTextHandler(&logOutput, nil)))
	input := Input{
		State:        "Recovering",
		FailureCount: 3,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			LastError: "AT port not found",
		},
	}

	if err := engine.writeFault(input, "CFUN cycle requested but AT port was not found"); err != nil {
		t.Fatal(err)
	}

	logText := logOutput.String()
	for _, want := range []string{"level=ERROR", `msg="modem recovery fault"`, "state=Recovering", "mode=ecm", "failure_count=3", `reason="CFUN cycle requested but AT port was not found"`} {
		if !strings.Contains(logText, want) {
			t.Fatalf("log output %q does not contain %q", logText, want)
		}
	}
}

func (p *fakeATProber) Probe(ctx context.Context, device string) (bool, error) {
	return true, nil
}

func (p *fakeATProber) Command(ctx context.Context, device string, command string) (string, error) {
	p.commands = append(p.commands, device+" "+command)
	return "\r\nOK\r\n", nil
}

func TestRecoverUsesDiscoveredATPortForCFUNReset(t *testing.T) {
	cfg := config.Default()
	cfg.CFUNResetAfter = 1
	prober := &fakeATProber{}
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.atProber = prober

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 1,
		Snapshot: modem.Snapshot{
			ATDevice:  "/dev/ttyUSB1",
			Mode:      config.ModeQMI,
			FaultType: modem.FaultTypeQMIDial,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionCFUNReset {
		t.Fatalf("action = %q, want %q", action, ActionCFUNReset)
	}
	if len(prober.commands) != 1 || prober.commands[0] != "/dev/ttyUSB1 AT+CFUN=1,1" {
		t.Fatalf("commands = %#v, want CFUN reset on discovered AT port", prober.commands)
	}
}

func TestRecoverQMIDialConfiguresInterface(t *testing.T) {
	cfg := config.Default()
	var commands []string
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.qmiProfilePath = filepath.Join(t.TempDir(), "qmi-network.conf")
	engine.lookPath = func(name string) (string, error) {
		if name == "resolvectl" {
			return "/usr/bin/resolvectl", nil
		}
		return "", os.ErrNotExist
	}
	var rawIPPath string
	var rawIPValue string
	engine.writeFile = func(path string, data []byte, perm os.FileMode) error {
		if path == engine.qmiProfilePath {
			return os.WriteFile(path, data, perm)
		}
		rawIPPath = path
		rawIPValue = string(data)
		return nil
	}
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		return nil
	}
	engine.commandOutput = func(ctx context.Context, args []string) (string, error) {
		commands = append(commands, fmt.Sprint(args))
		return `
IPv4 address: '10.10.1.20'
IPv4 subnet mask: '255.255.255.252'
IPv4 gateway address: '10.10.1.21'
IPv4 primary DNS: '8.8.8.8'
IPv4 secondary DNS: '8.8.4.4'
MTU: '1500'
`, nil
	}

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 1,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeQMI,
			QMIDevice: "/dev/cdc-wdm0",
			Interface: "wwan0",
			SIMStatus: "ready",
			FaultType: modem.FaultTypeQMIDial,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionQMIDial {
		t.Fatalf("action = %q, want %q", action, ActionQMIDial)
	}
	if rawIPPath != "/sys/class/net/wwan0/qmi/raw_ip" || rawIPValue != "Y\n" {
		t.Fatalf("raw IP write = %q %q, want wwan0 raw_ip enabled", rawIPPath, rawIPValue)
	}
	want := []string{
		"[qmi-network --profile=" + engine.qmiProfilePath + " /dev/cdc-wdm0 start]",
		"[qmicli -p -d /dev/cdc-wdm0 --wds-get-current-settings]",
		"[ip link set dev wwan0 up]",
		"[ip addr flush dev wwan0]",
		"[ip addr add 10.10.1.20/30 dev wwan0]",
		"[ip route replace default via 10.10.1.21 dev wwan0]",
		"[ip link set dev wwan0 mtu 1500]",
		"[resolvectl dns wwan0 8.8.8.8 8.8.4.4]",
		"[resolvectl domain wwan0 ~.]",
	}
	if fmt.Sprint(commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", commands, want)
	}
	profile, err := os.ReadFile(engine.qmiProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(profile) != "IP_TYPE=4\nPROXY=yes\n" {
		t.Fatalf("qmi-network profile = %q", string(profile))
	}
}

func TestRecoverQMIDialStopsWhenQMINetworkStartFails(t *testing.T) {
	cfg := config.Default()
	var commands []string
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.qmiProfilePath = filepath.Join(t.TempDir(), "qmi-network.conf")
	engine.writeFile = func(path string, data []byte, perm os.FileMode) error {
		if path == engine.qmiProfilePath {
			return os.WriteFile(path, data, perm)
		}
		return nil
	}
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		return fmt.Errorf("qmi-network start failed")
	}

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 1,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeQMI,
			QMIDevice: "/dev/cdc-wdm0",
			Interface: "wwan0",
			SIMStatus: "ready",
			FaultType: modem.FaultTypeQMIDial,
		},
	})
	if err == nil {
		t.Fatal("Recover() error = nil, want qmi-network start failure")
	}
	if action != ActionQMIDial {
		t.Fatalf("action = %q, want %q", action, ActionQMIDial)
	}
	want := []string{
		"[qmi-network --profile=" + engine.qmiProfilePath + " /dev/cdc-wdm0 start]",
	}
	if fmt.Sprint(commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", commands, want)
	}
}

func TestRecoverQMIDialReusesExistingQMINetworkSession(t *testing.T) {
	cfg := config.Default()
	var commands []string
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.qmiProfilePath = filepath.Join(t.TempDir(), "qmi-network.conf")
	engine.writeFile = func(path string, data []byte, perm os.FileMode) error {
		if path == engine.qmiProfilePath {
			return os.WriteFile(path, data, perm)
		}
		return nil
	}
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		if args[0] == "qmi-network" {
			return fmt.Errorf("exit status 3: cannot re-start network, PDH already exists")
		}
		return nil
	}
	engine.commandOutput = func(ctx context.Context, args []string) (string, error) {
		commands = append(commands, fmt.Sprint(args))
		return "IPv4 address: '10.10.1.20'\nIPv4 subnet mask: '255.255.255.252'\nIPv4 gateway address: '10.10.1.21'\n", nil
	}

	action, err := engine.Recover(context.Background(), Input{
		State: "Recovering", FailureCount: 1,
		Snapshot: modem.Snapshot{Mode: config.ModeQMI, QMIDevice: "/dev/cdc-wdm0", Interface: "wwan0", SIMStatus: "ready", FaultType: modem.FaultTypeQMIDial},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionQMIDial || len(commands) < 2 {
		t.Fatalf("action = %q, commands = %#v", action, commands)
	}
}

func TestRecoverQMIDialCleansStaleQMINetworkSession(t *testing.T) {
	cfg := config.Default()
	var commands []string
	startCalls := 0
	settingsCalls := 0
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.qmiProfilePath = filepath.Join(t.TempDir(), "qmi-network.conf")
	engine.writeFile = func(path string, data []byte, perm os.FileMode) error {
		if path == engine.qmiProfilePath {
			return os.WriteFile(path, data, perm)
		}
		return nil
	}
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		if args[0] == "qmi-network" && args[len(args)-1] == "start" {
			startCalls++
			if startCalls == 1 {
				return fmt.Errorf("exit status 3: cannot re-start network, PDH already exists")
			}
		}
		return nil
	}
	engine.commandOutput = func(ctx context.Context, args []string) (string, error) {
		commands = append(commands, fmt.Sprint(args))
		settingsCalls++
		if settingsCalls == 1 {
			return "", fmt.Errorf("QMI protocol error (15): 'OutOfCall'")
		}
		return "IPv4 address: '10.10.1.20'\nIPv4 subnet mask: '255.255.255.252'\nIPv4 gateway address: '10.10.1.21'\n", nil
	}

	_, err := engine.Recover(context.Background(), Input{
		State: "Recovering", FailureCount: 1,
		Snapshot: modem.Snapshot{Mode: config.ModeQMI, QMIDevice: "/dev/cdc-wdm0", Interface: "wwan0", SIMStatus: "ready", FaultType: modem.FaultTypeQMIDial},
	})
	if err != nil {
		t.Fatal(err)
	}
	if startCalls != 2 || settingsCalls != 2 {
		t.Fatalf("start calls = %d, settings calls = %d, commands = %#v", startCalls, settingsCalls, commands)
	}
	stopCommand := "[qmi-network --profile=" + engine.qmiProfilePath + " /dev/cdc-wdm0 stop]"
	if !containsString(commands, stopCommand) {
		t.Fatalf("commands = %#v, want stale session cleanup %q", commands, stopCommand)
	}
}

func TestRecoverQMIDialReplacesTimedOutStaleCID(t *testing.T) {
	cfg := config.Default()
	qmiDevice := "/dev/cdc-wdm-stale-cid-test"
	statePath := qmiNetworkStatePath(qmiDevice)
	if err := os.WriteFile(statePath, []byte("CID=\"7\"\nPDH=\"123\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(statePath)

	var commands []string
	startCalls := 0
	settingsCalls := 0
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.qmiProfilePath = filepath.Join(t.TempDir(), "qmi-network.conf")
	engine.writeFile = func(path string, data []byte, perm os.FileMode) error {
		if path == engine.qmiProfilePath {
			return os.WriteFile(path, data, perm)
		}
		return nil
	}
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		if args[0] == "qmi-network" && args[len(args)-1] == "start" {
			startCalls++
			if startCalls == 1 {
				return fmt.Errorf("exit status 3: cannot re-start network, PDH already exists")
			}
		}
		if args[0] == "qmi-network" && args[len(args)-1] == "stop" {
			return fmt.Errorf("Transaction timed out")
		}
		return nil
	}
	engine.commandOutput = func(ctx context.Context, args []string) (string, error) {
		commands = append(commands, fmt.Sprint(args))
		settingsCalls++
		if settingsCalls == 1 {
			return "", fmt.Errorf("qmicli failed: Transaction timed out; Client ID not released: CID: '7'")
		}
		return "IPv4 address: '10.10.1.20'\nIPv4 subnet mask: '255.255.255.252'\nIPv4 gateway address: '10.10.1.21'\n", nil
	}

	_, err := engine.Recover(context.Background(), Input{
		State: "Recovering", FailureCount: 1,
		Snapshot: modem.Snapshot{Mode: config.ModeQMI, QMIDevice: qmiDevice, Interface: "wwan0", SIMStatus: "ready", FaultType: modem.FaultTypeQMIDial},
	})
	if err != nil {
		t.Fatal(err)
	}
	if startCalls != 2 || settingsCalls != 2 {
		t.Fatalf("start calls = %d, settings calls = %d, commands = %#v", startCalls, settingsCalls, commands)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("stale qmi-network state still exists: %v", err)
	}
	wantFirstSettings := "[qmicli -p -d " + qmiDevice + " --wds-get-current-settings --client-cid=7 --client-no-release-cid]"
	wantSecondSettings := "[qmicli -p -d " + qmiDevice + " --wds-get-current-settings]"
	if !containsString(commands, wantFirstSettings) || !containsString(commands, wantSecondSettings) {
		t.Fatalf("commands = %#v, want stale CID query %q followed by fresh query %q", commands, wantFirstSettings, wantSecondSettings)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestQMINetworkCID(t *testing.T) {
	statePath := "/tmp/qmi-network-state-cdc-wdm-test"
	if err := os.WriteFile(statePath, []byte("CID=\"10\"\nPDH=\"123\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(statePath)
	if got := qmiNetworkCID("/dev/cdc-wdm-test"); got != "10" {
		t.Fatalf("qmiNetworkCID() = %q, want 10", got)
	}
}

func TestRecoverUsesECMDialWhenLocalIPMissing(t *testing.T) {
	cfg := config.Default()
	cfg.CFUNResetAfter = 3
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	var commands []string
	engine.commandRunner = func(ctx context.Context, args []string) error {
		commands = append(commands, fmt.Sprint(args))
		return nil
	}
	engine.lookPath = func(name string) (string, error) {
		if name == "udhcpc" {
			return "/sbin/udhcpc", nil
		}
		return "", os.ErrNotExist
	}

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 1,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			Interface: "usb0",
			SIMStatus: "ready",
			ModemIP:   "10.1.2.3",
			ATDevice:  "/dev/ttyUSB1",
			Connected: false,
			FaultType: modem.FaultTypeLocalNetwork,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionRedial {
		t.Fatalf("action = %q, want %q", action, ActionRedial)
	}
	want := []string{
		"[ip link set dev usb0 up]",
		"[udhcpc -i usb0 -q -n]",
	}
	if fmt.Sprint(commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", commands, want)
	}
}

func TestRecoverECMMobileNetworkFaultUsesFlightCycle(t *testing.T) {
	cfg := config.Default()
	cfg.CFUNResetAfter = 6
	prober := &fakeATProber{}
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.atProber = prober
	engine.sleep = func(time.Duration) {}

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 2,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			SIMStatus: "ready",
			ATDevice:  "/dev/ttyUSB1",
			FaultType: modem.FaultTypeMobileNetwork,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionCFUNFlight {
		t.Fatalf("action = %q, want %q", action, ActionCFUNFlight)
	}
	want := []string{"/dev/ttyUSB1 AT+CFUN=4", "/dev/ttyUSB1 AT+CFUN=1"}
	if fmt.Sprint(prober.commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", prober.commands, want)
	}
}

func TestRecoverECMSIMFaultUsesMinimumFunctionCycle(t *testing.T) {
	cfg := config.Default()
	prober := &fakeATProber{}
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.atProber = prober
	engine.sleep = func(time.Duration) {}

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 2,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			SIMStatus: "unknown",
			ATDevice:  "/dev/ttyUSB1",
			FaultType: modem.FaultTypeSIM,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionCFUNCycle {
		t.Fatalf("action = %q, want %q", action, ActionCFUNCycle)
	}
	want := []string{"/dev/ttyUSB1 AT+CFUN=0", "/dev/ttyUSB1 AT+CFUN=1"}
	if fmt.Sprint(prober.commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", prober.commands, want)
	}
}

func TestRecoverECMHardwareFaultDoesNothing(t *testing.T) {
	cfg := config.Default()
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))

	action, err := engine.Recover(context.Background(), Input{
		State:        "NoModem",
		FailureCount: cfg.CFUNResetAfter,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			FaultType: modem.FaultTypeModemHardware,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionNone {
		t.Fatalf("action = %q, want %q", action, ActionNone)
	}
}

func TestRecoverECMFaultEscalatesToCFUNReset(t *testing.T) {
	cfg := config.Default()
	prober := &fakeATProber{}
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.atProber = prober

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: cfg.CFUNResetAfter,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			SIMStatus: "ready",
			ATDevice:  "/dev/ttyUSB1",
			FaultType: modem.FaultTypeMobileNetwork,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != ActionCFUNReset {
		t.Fatalf("action = %q, want %q", action, ActionCFUNReset)
	}
	if len(prober.commands) != 1 || prober.commands[0] != "/dev/ttyUSB1 AT+CFUN=1,1" {
		t.Fatalf("commands = %#v, want CFUN reset", prober.commands)
	}
}

func TestRecoverECMDialFailsWhenNoDHCPClientFound(t *testing.T) {
	cfg := config.Default()
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.commandRunner = func(ctx context.Context, args []string) error { return nil }
	engine.lookPath = func(name string) (string, error) { return "", os.ErrNotExist }

	action, err := engine.Recover(context.Background(), Input{
		State:        "Recovering",
		FailureCount: 1,
		Snapshot: modem.Snapshot{
			Mode:      config.ModeECM,
			Interface: "usb0",
			SIMStatus: "ready",
			ModemIP:   "10.1.2.3",
			ATDevice:  "/dev/ttyUSB1",
			Connected: false,
		},
	})
	if err == nil {
		t.Fatal("Recover() error = nil, want missing DHCP client error")
	}
	if action != ActionRedial {
		t.Fatalf("action = %q, want %q", action, ActionRedial)
	}
}
