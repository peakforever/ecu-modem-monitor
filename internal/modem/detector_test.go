package modem

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ecu-modem-monitor/internal/config"
)

type fakeATProber struct {
	probeOK   map[string]bool
	responses map[string]string
	commands  []string
	probes    int
}

func (p *fakeATProber) Probe(ctx context.Context, device string) (bool, error) {
	p.probes++
	return p.probeOK[device], nil
}

func (p *fakeATProber) Command(ctx context.Context, device string, command string) (string, error) {
	p.commands = append(p.commands, device+" "+command)
	return p.responses[device+" "+command], nil
}

type fakeTimeoutATProber struct {
	fakeATProber
	timeouts []time.Duration
}

func (p *fakeTimeoutATProber) CommandTimeout(ctx context.Context, device string, command string, timeout time.Duration) (string, error) {
	p.timeouts = append(p.timeouts, timeout)
	return p.Command(ctx, device, command)
}

func TestLinuxDetectorDiscoversATPortForQMI(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	mustWriteFile(t, filepath.Join(devDir, "ttyUSB0"), "")
	atDevice := filepath.Join(devDir, "ttyUSB1")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(devDir, "cdc-wdm0"), "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "wwan0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	prober := &fakeATProber{
		probeOK: map[string]bool{atDevice: true},
		responses: map[string]string{
			atDevice + " AT+CPIN?": "\r\n+CPIN: READY\r\n\r\nOK\r\n",
		},
	}
	detector.atProbe = prober

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Mode != config.ModeQMI {
		t.Fatalf("Mode = %q, want %q", snapshot.Mode, config.ModeQMI)
	}
	if snapshot.ATDevice != atDevice {
		t.Fatalf("ATDevice = %q, want %q", snapshot.ATDevice, atDevice)
	}
	if !snapshot.ModemPresent || !snapshot.SIMPresent || !snapshot.InterfaceUp {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	if snapshot.Connected {
		t.Fatalf("Connected = true, want false without QMI WDS/IP/route")
	}
	if _, err := detector.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if prober.probes != 2 {
		t.Fatalf("AT probes = %d, want 2 from first Detect only", prober.probes)
	}
}

func TestLinuxDetectorQMIFastPathUsesIPRouteAndGatewayPing(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB1")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(devDir, "cdc-wdm0"), "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "wwan0", "operstate"), "up\n")

	oldIPv4Address := ipv4AddressFunc
	oldDefaultRoute := hasDefaultRouteFunc
	oldDefaultGateway := defaultGatewayFunc
	oldPingGateway := pingGatewayFunc
	defer func() {
		ipv4AddressFunc = oldIPv4Address
		hasDefaultRouteFunc = oldDefaultRoute
		defaultGatewayFunc = oldDefaultGateway
		pingGatewayFunc = oldPingGateway
	}()
	ipv4AddressFunc = func(ctx context.Context, iface string) string {
		if iface == "wwan0" {
			return "10.1.2.100"
		}
		return ""
	}
	hasDefaultRouteFunc = func(ctx context.Context, iface string) bool {
		return iface == "wwan0"
	}
	defaultGatewayFunc = func(ctx context.Context, iface string) string {
		if iface == "wwan0" {
			return "10.1.2.1"
		}
		return ""
	}
	pingGatewayFunc = func(ctx context.Context, iface string, gateway string) bool {
		return iface == "wwan0" && gateway == "10.1.2.1"
	}

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	prober := &fakeATProber{
		probeOK: map[string]bool{atDevice: true},
	}
	detector.atProbe = prober

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Connected {
		t.Fatalf("Connected = false, want true: %+v", snapshot)
	}
	if snapshot.Gateway != "10.1.2.1" {
		t.Fatalf("Gateway = %q, want 10.1.2.1", snapshot.Gateway)
	}
	if containsCommand(prober.commands, atDevice+" AT+CPIN?") {
		t.Fatalf("commands = %#v, did not want SIM query on connected QMI fast path", prober.commands)
	}
}

func TestLinuxDetectorDetectsECMMode(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.sleep = func(context.Context, time.Duration) error { return nil }
	detector.atProbe = &fakeATProber{
		probeOK: map[string]bool{atDevice: true},
		responses: map[string]string{
			atDevice + " AT+CPIN?":            "\r\n+CPIN: READY\r\n\r\nOK\r\n",
			atDevice + " AT+QNETDEVCTL=3,1,1": "\r\nOK\r\n",
		},
	}

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Mode != config.ModeECM {
		t.Fatalf("Mode = %q, want %q", snapshot.Mode, config.ModeECM)
	}
	if snapshot.Interface != "usb0" {
		t.Fatalf("Interface = %q, want usb0", snapshot.Interface)
	}
	if !snapshot.ModemPresent || !snapshot.SIMPresent || !snapshot.InterfaceUp {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	if snapshot.Connected {
		t.Fatalf("Connected = true, want false without ECM modem IP/local IP/route")
	}
	if snapshot.FaultType != FaultTypeMobileNetwork {
		t.Fatalf("FaultType = %q, want %q", snapshot.FaultType, FaultTypeMobileNetwork)
	}
}

func TestLinuxDetectorMarksMissingATPortAsHardwareFault(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = &fakeATProber{probeOK: map[string]bool{}}

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.FaultType != FaultTypeModemHardware {
		t.Fatalf("FaultType = %q, want %q", snapshot.FaultType, FaultTypeModemHardware)
	}
	if snapshot.ModemPresent {
		t.Fatalf("ModemPresent = true, want false for missing AT port")
	}
	if snapshot.ATDevice != "" {
		t.Fatalf("ATDevice = %q, want empty when AT port is not found", snapshot.ATDevice)
	}
}

func TestLinuxDetectorInitializesECMBeforeLinkDetection(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	prober := &fakeTimeoutATProber{
		fakeATProber: fakeATProber{
			probeOK: map[string]bool{atDevice: true},
			responses: map[string]string{
				atDevice + " AT+CPIN?":            "\r\n+CPIN: READY\r\n\r\nOK\r\n",
				atDevice + " AT+QNETDEVCTL=3,1,1": "\r\nOK\r\n",
				atDevice + " AT+CGPADDR=1":        "\r\n+CGPADDR: 1,\"10.1.2.3\"\r\n\r\nOK\r\n",
			},
		},
	}
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = prober
	detector.sleep = func(context.Context, time.Duration) error { return nil }

	if _, err := detector.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(prober.timeouts) != 1 || prober.timeouts[0] != 2*time.Second {
		t.Fatalf("timeouts = %#v, want one 2s ECM init timeout", prober.timeouts)
	}
	if !containsCommand(prober.commands, atDevice+" AT+QNETDEVCTL=3,1,1") {
		t.Fatalf("commands = %#v, want ECM init command", prober.commands)
	}
	if containsCommand(prober.commands, atDevice+" AT+QNETDEVCTL?") {
		t.Fatalf("commands = %#v, did not want QNETDEVCTL query during ECM monitor", prober.commands)
	}

	if _, err := detector.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countCommand(prober.commands, atDevice+" AT+QNETDEVCTL=3,1,1") != 1 {
		t.Fatalf("commands = %#v, want ECM init command only once", prober.commands)
	}
}

func TestLinuxDetectorECMFastPathSkipsSIMAndRegistrationWhenConnected(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	oldIPv4Address := ipv4AddressFunc
	oldDefaultRoute := hasDefaultRouteFunc
	defer func() {
		ipv4AddressFunc = oldIPv4Address
		hasDefaultRouteFunc = oldDefaultRoute
	}()
	ipv4AddressFunc = func(ctx context.Context, iface string) string {
		if iface == "usb0" {
			return "10.1.2.100"
		}
		return ""
	}
	hasDefaultRouteFunc = func(ctx context.Context, iface string) bool {
		return iface == "usb0"
	}

	cfg := config.Default()
	cfg.Enabled = true
	prober := &fakeTimeoutATProber{
		fakeATProber: fakeATProber{
			probeOK: map[string]bool{atDevice: true},
			responses: map[string]string{
				atDevice + " AT+QNETDEVCTL=3,1,1": "\r\nOK\r\n",
				atDevice + " AT+CGPADDR=1":        "\r\n+CGPADDR: 1,\"10.1.2.3\"\r\n\r\nOK\r\n",
			},
		},
	}
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = prober
	detector.sleep = func(context.Context, time.Duration) error { return nil }

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Connected {
		t.Fatalf("Connected = false, want true: %+v", snapshot)
	}
	if containsCommand(prober.commands, atDevice+" AT+CPIN?") || containsCommand(prober.commands, atDevice+" AT+CEREG?") || containsCommand(prober.commands, atDevice+" AT+CREG?") {
		t.Fatalf("commands = %#v, did not want SIM or registration queries on connected ECM fast path", prober.commands)
	}
}

func TestLinuxDetectorECMSIMFaultSkipsRegistrationAndLinkFaultHandling(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	prober := &fakeTimeoutATProber{
		fakeATProber: fakeATProber{
			probeOK: map[string]bool{atDevice: true},
			responses: map[string]string{
				atDevice + " AT+QNETDEVCTL=3,1,1": "\r\nOK\r\n",
				atDevice + " AT+CPIN?":            "\r\n+CPIN: SIM PIN\r\n\r\nOK\r\n",
			},
		},
	}
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = prober
	detector.sleep = func(context.Context, time.Duration) error { return nil }

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.FaultType != FaultTypeSIM {
		t.Fatalf("FaultType = %q, want %q", snapshot.FaultType, FaultTypeSIM)
	}
	if containsCommand(prober.commands, atDevice+" AT+CEREG?") || containsCommand(prober.commands, atDevice+" AT+CREG?") {
		t.Fatalf("commands = %#v, did not want registration queries when SIM is not ready", prober.commands)
	}
	if snapshot.ModemIP != "" {
		t.Fatalf("ModemIP = %q, want empty because link diagnostics stop at SIM fault", snapshot.ModemIP)
	}
}

func TestLinuxDetectorLogsECMInitializationFaultAfterThreeAttempts(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	faultLog := filepath.Join(root, "fault.log")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	cfg.FaultLogPath = faultLog
	prober := &fakeTimeoutATProber{
		fakeATProber: fakeATProber{
			probeOK: map[string]bool{atDevice: true},
			responses: map[string]string{
				atDevice + " AT+CPIN?":            "\r\n+CPIN: READY\r\n\r\nOK\r\n",
				atDevice + " AT+QNETDEVCTL=3,1,1": "\r\nERROR\r\n",
			},
		},
	}
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = prober

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if countCommand(prober.commands, atDevice+" AT+QNETDEVCTL=3,1,1") != 3 {
		t.Fatalf("commands = %#v, want three ECM init attempts", prober.commands)
	}
	if snapshot.LastError != "ECM module initialization failed" {
		t.Fatalf("LastError = %q, want ECM initialization failure", snapshot.LastError)
	}
	if snapshot.FaultType != FaultTypeECMInit {
		t.Fatalf("FaultType = %q, want %q", snapshot.FaultType, FaultTypeECMInit)
	}
	data, err := os.ReadFile(faultLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "" {
		t.Fatal("fault log is empty")
	}
}

func containsCommand(commands []string, command string) bool {
	return countCommand(commands, command) > 0
}

func countCommand(commands []string, command string) int {
	count := 0
	for _, item := range commands {
		if item == command {
			count++
		}
	}
	return count
}

func mustWriteFile(t *testing.T, path string, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
