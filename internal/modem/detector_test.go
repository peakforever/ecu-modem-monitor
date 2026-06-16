package modem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ecu-modem-monitor/internal/config"
)

type fakeATProber struct {
	probeOK   map[string]bool
	responses map[string]string
	commands  []string
	probed    []string
	probes    int
}

func (p *fakeATProber) Probe(ctx context.Context, device string) (bool, error) {
	p.probes++
	p.probed = append(p.probed, device)
	return p.probeOK[device], nil
}

func (p *fakeATProber) Command(ctx context.Context, device string, command string) (string, error) {
	p.commands = append(p.commands, device+" "+command)
	return p.responses[device+" "+command], nil
}

type deadlineATProber struct {
	okDevice string
}

func (p deadlineATProber) Probe(ctx context.Context, device string) (bool, error) {
	if device == p.okDevice {
		return true, nil
	}
	return false, context.DeadlineExceeded
}

func (p deadlineATProber) Command(ctx context.Context, device string, command string) (string, error) {
	return "\r\nOK\r\n", nil
}

type blockingATProber struct{}

func (p blockingATProber) Probe(ctx context.Context, device string) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func (p blockingATProber) Command(ctx context.Context, device string, command string) (string, error) {
	return "", ctx.Err()
}

type fakeTimeoutATProber struct {
	fakeATProber
	timeouts []time.Duration
}

func (p *fakeTimeoutATProber) CommandTimeout(ctx context.Context, device string, command string, timeout time.Duration) (string, error) {
	p.timeouts = append(p.timeouts, timeout)
	return p.Command(ctx, device, command)
}

func TestLinuxDetectorContinuesAfterCandidateProbeTimeout(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	ttyUSB0 := filepath.Join(devDir, "ttyUSB0")
	ttyUSB2 := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, ttyUSB0, "")
	mustWriteFile(t, ttyUSB2, "")

	cfg := config.Default()
	cfg.ATDevice = "/dev/ttyUSB4"
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.atProbe = deadlineATProber{okDevice: ttyUSB2}

	got, err := detector.discoverATDevice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != ttyUSB2 {
		t.Fatalf("discoverATDevice() = %q, want %q", got, ttyUSB2)
	}
}

func TestLinuxDetectorPrefersConfiguredATDevice(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	slowDevice := filepath.Join(devDir, "ttyUSB0")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, slowDevice, "")
	mustWriteFile(t, atDevice, "")

	cfg := config.Default()
	cfg.ATDevice = "/dev/ttyUSB2"
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	prober := &fakeATProber{
		probeOK: map[string]bool{atDevice: true},
	}
	detector.atProbe = prober

	got, err := detector.discoverATDevice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != atDevice {
		t.Fatalf("discoverATDevice() = %q, want %q", got, atDevice)
	}
	if prober.probes != 1 {
		t.Fatalf("AT probes = %d, want 1 configured-device probe", prober.probes)
	}
	if fmt.Sprint(prober.probed) != fmt.Sprint([]string{atDevice}) {
		t.Fatalf("probed = %#v, want only %#v", prober.probed, atDevice)
	}
}

func TestLinuxDetectorDoesNotCacheATFailureWhenDiscoveryContextExpires(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	sysDir := filepath.Join(root, "sys")
	atDevice := filepath.Join(devDir, "ttyUSB2")
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(devDir, "cdc-wdm0"), "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "wwan0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = blockingATProber{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := detector.Detect(ctx); err != nil {
		t.Fatal(err)
	}
	if detector.staticChecked {
		t.Fatal("staticChecked = true, want false after discovery context timeout")
	}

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
	if snapshot.ATDevice != atDevice {
		t.Fatalf("ATDevice = %q, want %q after retry", snapshot.ATDevice, atDevice)
	}
}

func TestLinuxDetectorTreatsCandidateTimeoutAsTemporaryDiscoveryFailure(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	mustWriteFile(t, filepath.Join(devDir, "ttyUSB2"), "")

	cfg := config.Default()
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.atProbe = deadlineATProber{}

	_, err := detector.discoverATDevice(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("discoverATDevice() error = %v, want context deadline exceeded", err)
	}
}

func TestLinuxDetectorATCandidatesScanTTYUSBInOrder(t *testing.T) {
	root := t.TempDir()
	devDir := filepath.Join(root, "dev")
	for _, name := range []string{"ttyUSB0", "ttyUSB1", "ttyUSB2", "ttyUSB3"} {
		mustWriteFile(t, filepath.Join(devDir, name), "")
	}

	cfg := config.Default()
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir

	got := detector.ttyUSBCandidates()
	want := []string{
		filepath.Join(devDir, "ttyUSB0"),
		filepath.Join(devDir, "ttyUSB1"),
		filepath.Join(devDir, "ttyUSB2"),
		filepath.Join(devDir, "ttyUSB3"),
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("ttyUSBCandidates() = %#v, want %#v", got, want)
	}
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

func TestLinuxDetectorQMIFastPathUsesIPAndDefaultRouteWithoutGatewayPing(t *testing.T) {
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
	oldQMICurrent := qmiCurrentFunc
	defer func() {
		ipv4AddressFunc = oldIPv4Address
		hasDefaultRouteFunc = oldDefaultRoute
		defaultGatewayFunc = oldDefaultGateway
		pingGatewayFunc = oldPingGateway
		qmiCurrentFunc = oldQMICurrent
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
		return false
	}
	qmiCurrentFunc = func(ctx context.Context, qmiDevice string) (bool, error) {
		return qmiDevice == filepath.Join(devDir, "cdc-wdm0"), nil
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
	if !snapshot.SIMPresent || snapshot.SIMStatus != "ready" {
		t.Fatalf("SIM state = %t/%q, want present/ready", snapshot.SIMPresent, snapshot.SIMStatus)
	}
	if !snapshot.NetworkRegistered || snapshot.NetworkStatus != "registered" {
		t.Fatalf("network state = %t/%q, want registered", snapshot.NetworkRegistered, snapshot.NetworkStatus)
	}
	if containsCommand(prober.commands, atDevice+" AT+CPIN?") {
		t.Fatalf("commands = %#v, did not want SIM query on connected QMI fast path", prober.commands)
	}
}

func TestLinuxDetectorQMIFastPathRequiresCurrentSettings(t *testing.T) {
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
	oldQMICurrent := qmiCurrentFunc
	defer func() {
		ipv4AddressFunc = oldIPv4Address
		hasDefaultRouteFunc = oldDefaultRoute
		defaultGatewayFunc = oldDefaultGateway
		qmiCurrentFunc = oldQMICurrent
	}()
	ipv4AddressFunc = func(ctx context.Context, iface string) string {
		return "10.1.2.100"
	}
	hasDefaultRouteFunc = func(ctx context.Context, iface string) bool {
		return true
	}
	defaultGatewayFunc = func(ctx context.Context, iface string) string {
		return "10.1.2.1"
	}
	qmiCurrentFunc = func(ctx context.Context, qmiDevice string) (bool, error) {
		return false, nil
	}

	cfg := config.Default()
	cfg.Enabled = true
	detector := NewLinuxDetector(cfg)
	detector.devDir = devDir
	detector.sysDir = sysDir
	detector.atProbe = &fakeATProber{
		probeOK: map[string]bool{atDevice: true},
		responses: map[string]string{
			atDevice + " AT+CPIN?": "\r\n+CPIN: READY\r\n\r\nOK\r\n",
		},
	}

	snapshot, err := detector.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Connected {
		t.Fatalf("Connected = true, want false without QMI current settings: %+v", snapshot)
	}
}

func TestFirstQMISettingParsesEC20CurrentSettings(t *testing.T) {
	output := `[/dev/cdc-wdm0] Current settings retrieved:
           IP Family: IPv4
        IPv4 address: 10.6.181.55
    IPv4 subnet mask: 255.255.255.240
IPv4 gateway address: 10.6.181.56
    IPv4 primary DNS: 219.141.136.10
  IPv4 secondary DNS: 219.141.140.10
                 MTU: 1500
`
	if got := firstQMISetting(output, `(?i)IPv4 address:\s*'?([0-9.]+)'?`); got != "10.6.181.55" {
		t.Fatalf("IPv4 address = %q, want 10.6.181.55", got)
	}
	if got := firstQMISetting(output, `(?i)IPv4 gateway address:\s*'?([0-9.]+)'?`); got != "10.6.181.56" {
		t.Fatalf("IPv4 gateway = %q, want 10.6.181.56", got)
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
	if !snapshot.SIMPresent || snapshot.SIMStatus != "ready" {
		t.Fatalf("SIM state = %t/%q, want present/ready", snapshot.SIMPresent, snapshot.SIMStatus)
	}
	if !snapshot.NetworkRegistered || snapshot.NetworkStatus != "registered" {
		t.Fatalf("network state = %t/%q, want registered", snapshot.NetworkRegistered, snapshot.NetworkStatus)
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
	mustWriteFile(t, atDevice, "")
	mustWriteFile(t, filepath.Join(sysDir, "class", "net", "usb0", "operstate"), "up\n")

	cfg := config.Default()
	cfg.Enabled = true
	var logOutput bytes.Buffer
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
	detector.SetLogger(slog.New(slog.NewTextHandler(&logOutput, nil)))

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
	logText := logOutput.String()
	for _, want := range []string{"level=ERROR", `msg="modem fault"`, "mode=ecm", `reason="modem ecm initialization failed"`} {
		if !strings.Contains(logText, want) {
			t.Fatalf("log output %q does not contain %q", logText, want)
		}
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
