package recovery

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
)

type fakeATProber struct {
	commands []string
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
	dnsPath := filepath.Join(t.TempDir(), "resolv.conf")
	var commands []string
	engine := NewEngine(cfg, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	engine.dnsPath = dnsPath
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
	want := []string{
		"[qmicli -p -d /dev/cdc-wdm0 --wds-start-network=ip-type=4 --client-no-release-cid]",
		"[qmicli -p -d /dev/cdc-wdm0 --wds-get-current-settings]",
		"[ip link set dev wwan0 up]",
		"[ip addr flush dev wwan0]",
		"[ip addr add 10.10.1.20/30 dev wwan0]",
		"[ip route replace default via 10.10.1.21 dev wwan0]",
		"[ip link set dev wwan0 mtu 1500]",
	}
	if fmt.Sprint(commands) != fmt.Sprint(want) {
		t.Fatalf("commands = %#v, want %#v", commands, want)
	}
	dns, err := os.ReadFile(dnsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(dns) != "nameserver 8.8.8.8\nnameserver 8.8.4.4\n" {
		t.Fatalf("dns = %q, want primary and secondary nameservers", string(dns))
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
