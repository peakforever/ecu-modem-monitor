package modem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ecu-modem-monitor/internal/config"
)

var (
	ipv4AddressFunc     = ipv4Address
	hasDefaultRouteFunc = hasDefaultRoute
	defaultGatewayFunc  = defaultGateway
	pingGatewayFunc     = pingGateway
	qmiCurrentFunc      = qmiCurrentSettings
)

const (
	FaultTypeNone          = ""
	FaultTypeModemHardware = "modem_hardware_fault"
	FaultTypeSIM           = "sim_fault"
	FaultTypeMobileNetwork = "mobile_network_fault"
	FaultTypeLocalNetwork  = "local_network_fault"
	FaultTypeQMIDial       = "qmi_dial_fault"
	FaultTypeECMInit       = "ecm_init_fault"
)

const atProbeTimeout = 2 * time.Second

type Snapshot struct {
	Enabled           bool      `json:"enable"`
	Mode              string    `json:"mode"`
	ATDevice          string    `json:"at_device,omitempty"`
	QMIDevice         string    `json:"qmi_device,omitempty"`
	ModemPresent      bool      `json:"modem_present"`
	SIMPresent        bool      `json:"sim_present"`
	SIMStatus         string    `json:"sim_status"`
	NetworkRegistered bool      `json:"network_registered"`
	NetworkStatus     string    `json:"network_status"`
	DialStatus        string    `json:"dial_status"`
	IPAddress         string    `json:"ip_address,omitempty"`
	LocalIPAddress    string    `json:"ecm_local_ip_address,omitempty"`
	DefaultRoute      bool      `json:"default_route"`
	Gateway           string    `json:"gateway,omitempty"`
	ModemIP           string    `json:"modem_ip,omitempty"`
	Interface         string    `json:"interface"`
	InterfaceUp       bool      `json:"interface_up"`
	Connected         bool      `json:"connected"`
	FaultType         string    `json:"fault_type,omitempty"`
	LastError         string    `json:"last_error,omitempty"`
	CheckedAt         time.Time `json:"checked_at"`
	DetectionNotes    string    `json:"detection_notes,omitempty"`
}

type Detector interface {
	Detect(ctx context.Context) (Snapshot, error)
}

type LinuxDetector struct {
	cfg           config.Config
	devDir        string
	sysDir        string
	atProbe       ATProber
	logger        *slog.Logger
	sleep         func(context.Context, time.Duration) error
	staticChecked bool
	ecmInitDone   bool
	atDevice      string
	mode          string
	qmiDevice     string
	netInterface  string
}

func NewLinuxDetector(cfg config.Config) *LinuxDetector {
	return &LinuxDetector{
		cfg:     cfg,
		devDir:  "/dev",
		sysDir:  "/sys",
		atProbe: SerialATProber{},
		logger:  slog.Default(),
		sleep:   sleepContext,
	}
}

func (d *LinuxDetector) SetLogger(logger *slog.Logger) {
	d.logger = logger
}

func (d *LinuxDetector) Detect(ctx context.Context) (Snapshot, error) {
	select {
	case <-ctx.Done():
		return Snapshot{}, ctx.Err()
	default:
	}

	snapshot := Snapshot{
		Enabled:       d.cfg.Enabled,
		Mode:          d.cfg.Mode,
		ATDevice:      d.cfg.ATDevice,
		QMIDevice:     d.cfg.QMIDevice,
		Interface:     d.cfg.NetworkInterface,
		SIMStatus:     "unknown",
		NetworkStatus: "unknown",
		DialStatus:    "unknown",
		CheckedAt:     time.Now().UTC(),
	}

	d.detectStatic(ctx, &snapshot)

	if d.cfg.Enabled && snapshot.ATDevice == "" {
		snapshot.ModemPresent = false
		snapshot.FaultType = FaultTypeModemHardware
		snapshot.LastError = "AT port not found"
		snapshot.DialStatus = "hardware_fault"
		return snapshot, nil
	}
	if d.cfg.Enabled && snapshot.Mode == config.ModeQMI && !pathExists(snapshot.QMIDevice) {
		snapshot.ModemPresent = false
		snapshot.FaultType = FaultTypeModemHardware
		snapshot.LastError = "QMI device not found"
		snapshot.DialStatus = "hardware_fault"
		return snapshot, nil
	}

	snapshot.ModemPresent = d.modemDevicePresent(snapshot)
	if !snapshot.ModemPresent {
		snapshot.FaultType = FaultTypeModemHardware
		snapshot.LastError = "modem device not found"
		snapshot.DialStatus = "not_present"
		return snapshot, nil
	}

	if !d.cfg.Enabled {
		snapshot.DetectionNotes = "monitor disabled by configuration"
		snapshot.DialStatus = "disabled"
		return snapshot, nil
	}

	if snapshot.Mode == config.ModeQMI {
		if err := d.detectInterfaceState(&snapshot); err != nil {
			return snapshot, nil
		}
		d.detectLink(ctx, &snapshot)
		if snapshot.Connected {
			setConnectedRadioState(&snapshot)
			return snapshot, nil
		}
	}

	if snapshot.Mode == config.ModeECM {
		if err := d.detectInterfaceState(&snapshot); err != nil {
			return snapshot, nil
		}
		d.initializeECM(ctx, &snapshot)
		d.detectLink(ctx, &snapshot)
		if snapshot.Connected {
			setConnectedRadioState(&snapshot)
			return snapshot, nil
		}
	}

	d.logger.Info("detecting SIM state", "at_device", snapshot.ATDevice)
	simPresent, simStatus, err := d.detectSIM(ctx, snapshot.ATDevice)
	if err != nil {
		snapshot.LastError = err.Error()
	}
	snapshot.SIMPresent = simPresent
	snapshot.SIMStatus = simStatus

	if (snapshot.Mode == config.ModeECM || snapshot.Mode == config.ModeQMI) && snapshot.SIMStatus != "ready" {
		d.setRadioDiagnostic(&snapshot)
		return snapshot, nil
	}

	registered, networkStatus := d.detectRegistration(ctx, snapshot.ATDevice)
	snapshot.NetworkRegistered = registered
	snapshot.NetworkStatus = networkStatus

	if snapshot.Mode == config.ModeECM {
		d.detectLink(ctx, &snapshot)
		d.setRadioDiagnostic(&snapshot)
		return snapshot, nil
	}

	if snapshot.Mode == config.ModeQMI {
		if !snapshot.NetworkRegistered {
			d.setRadioDiagnostic(&snapshot)
			return snapshot, nil
		}
		d.detectLink(ctx, &snapshot)
		d.setRadioDiagnostic(&snapshot)
		return snapshot, nil
	}

	if err := d.detectInterfaceState(&snapshot); err != nil {
		return snapshot, nil
	}
	d.detectLink(ctx, &snapshot)
	return snapshot, nil
}

func setConnectedRadioState(snapshot *Snapshot) {
	// An active cellular data session proves that the SIM is usable and the
	// modem is registered. Keep the connected fast path free of extra AT I/O.
	snapshot.SIMPresent = true
	snapshot.SIMStatus = "ready"
	snapshot.NetworkRegistered = true
	snapshot.NetworkStatus = "registered"
}

func (d *LinuxDetector) detectInterfaceState(snapshot *Snapshot) error {
	d.logger.Info("detecting interface state", "interface", snapshot.Interface)
	interfaceUp, err := interfaceOperUp(d.netPath(snapshot.Interface))
	if err != nil {
		snapshot.LastError = err.Error()
		return err
	}
	snapshot.InterfaceUp = interfaceUp
	return nil
}

func (d *LinuxDetector) setRadioDiagnostic(snapshot *Snapshot) {
	if snapshot.Connected || snapshot.LastError != "" {
		return
	}
	switch {
	case snapshot.SIMStatus != "ready":
		snapshot.FaultType = FaultTypeSIM
		snapshot.LastError = "SIM is not ready"
	case snapshot.Mode == config.ModeQMI && !snapshot.NetworkRegistered:
		snapshot.FaultType = FaultTypeMobileNetwork
		snapshot.LastError = "network is not registered"
	case snapshot.Mode == config.ModeQMI:
		snapshot.FaultType = FaultTypeQMIDial
		snapshot.LastError = "QMI network is not connected"
	case snapshot.ModemIP == "":
		snapshot.FaultType = FaultTypeMobileNetwork
		snapshot.LastError = "ECM modem IP is missing"
	case snapshot.LocalIPAddress == "":
		snapshot.FaultType = FaultTypeLocalNetwork
		snapshot.LastError = "ECM local IP is missing"
	case !snapshot.DefaultRoute:
		snapshot.FaultType = FaultTypeLocalNetwork
		snapshot.LastError = "ECM default route is missing"
	}
}

func (d *LinuxDetector) detectStatic(ctx context.Context, snapshot *Snapshot) {
	if d.staticChecked {
		snapshot.ATDevice = d.atDevice
		snapshot.Mode = d.mode
		snapshot.QMIDevice = d.qmiDevice
		snapshot.Interface = d.netInterface
		return
	}

	d.logger.Info("detecting AT port")
	atDevice, atErr := d.discoverATDevice(ctx)
	if atErr == nil && atDevice != "" {
		snapshot.ATDevice = atDevice
		d.logger.Info("AT port detected", "device", atDevice)
	} else if atErr != nil {
		snapshot.ATDevice = ""
		snapshot.DetectionNotes = atErr.Error()
		d.logger.Info("AT port not detected", "error", atErr)
		if errors.Is(atErr, context.Canceled) || errors.Is(atErr, context.DeadlineExceeded) {
			return
		}
	}

	d.logger.Info("detecting modem mode and network interface")
	mode, qmiDevice, networkInterface := d.detectModeAndInterface(snapshot.ATDevice)
	snapshot.Mode = mode
	snapshot.QMIDevice = qmiDevice
	snapshot.Interface = networkInterface
	d.logger.Info("modem mode detected", "mode", mode, "qmi_device", qmiDevice, "interface", networkInterface)

	d.atDevice = snapshot.ATDevice
	d.mode = snapshot.Mode
	d.qmiDevice = snapshot.QMIDevice
	d.netInterface = snapshot.Interface
	d.staticChecked = true
}

func (d *LinuxDetector) discoverATDevice(ctx context.Context) (string, error) {
	if d.cfg.ATDevice != "" {
		device := d.devicePath(d.cfg.ATDevice)
		if pathExists(device) {
			d.logger.Info("probing configured AT device", "device", device)
			ok, err := d.probeATDevice(ctx, device)
			if err == nil && ok {
				return device, nil
			}
			if err != nil {
				d.logger.Info("configured AT device probe failed", "device", device, "error", err)
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					if ctx.Err() != nil {
						return "", ctx.Err()
					}
				}
			} else {
				d.logger.Info("configured AT device did not respond OK", "device", device)
			}
		} else {
			d.logger.Info("configured AT device does not exist", "device", device)
		}
	}

	devices := d.ttyUSBCandidates()
	d.logger.Info("AT candidate ports found", "count", len(devices))
	probeTimedOut := false
	for _, device := range devices {
		if d.cfg.ATDevice != "" && device == d.devicePath(d.cfg.ATDevice) {
			continue
		}
		d.logger.Info("probing AT candidate", "device", device)
		ok, err := d.probeATDevice(ctx, device)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				probeTimedOut = true
			}
			d.logger.Info("AT candidate probe failed", "device", device, "error", err)
			continue
		}
		if ok {
			return device, nil
		}
		d.logger.Info("AT candidate did not respond OK", "device", device)
	}
	if probeTimedOut {
		return "", context.DeadlineExceeded
	}
	return "", errors.New("AT port not found")
}

func (d *LinuxDetector) probeATDevice(ctx context.Context, device string) (bool, error) {
	probeCtx, cancel := context.WithTimeout(ctx, atProbeTimeout)
	defer cancel()
	return d.atProbe.Probe(probeCtx, device)
}

func (d *LinuxDetector) ttyUSBCandidates() []string {
	var devices []string
	for i := 0; i <= 4; i++ {
		device := filepath.Join(d.devDir, fmt.Sprintf("ttyUSB%d", i))
		if pathExists(device) {
			devices = append(devices, device)
		}
	}
	return devices
}

func (d *LinuxDetector) detectModeAndInterface(atDevice string) (string, string, string) {
	qmiDevice := d.devicePath(d.cfg.QMIDevice)
	if pathExists(qmiDevice) {
		return config.ModeQMI, qmiDevice, d.firstNetworkInterface([]string{d.cfg.NetworkInterface, "wwan0"})
	}
	if iface := d.firstNetworkInterface([]string{d.cfg.NetworkInterface, "usb0", "eth1", "eth2"}); iface != "" {
		return config.ModeECM, "", iface
	}
	if atDevice != "" {
		return config.ModeECM, "", d.cfg.NetworkInterface
	}
	return d.cfg.Mode, qmiDevice, d.cfg.NetworkInterface
}

func (d *LinuxDetector) firstNetworkInterface(candidates []string) string {
	seen := map[string]bool{}
	for _, name := range candidates {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if networkInterfaceExists(d.netPath(name)) {
			return name
		}
	}
	return ""
}

func (d *LinuxDetector) detectSIM(ctx context.Context, atDevice string) (bool, string, error) {
	if atDevice == "" {
		return false, "unknown", nil
	}
	response, err := d.atProbe.Command(ctx, atDevice, "AT+CPIN?")
	if err != nil {
		return false, "unknown", fmt.Errorf("SIM detection failed on %s: %w", atDevice, err)
	}
	if strings.Contains(response, "+CPIN: READY") {
		return true, "ready", nil
	}
	if strings.Contains(response, "+CPIN: SIM PIN") {
		return true, "pin_required", nil
	}
	if strings.Contains(response, "+CPIN: SIM PUK") {
		return true, "puk_required", nil
	}
	lower := strings.ToLower(response)
	if strings.Contains(lower, "not inserted") || strings.Contains(lower, "not_inserted") || strings.Contains(lower, "sim failure") || strings.Contains(lower, "cme error") {
		return false, "not_inserted", nil
	}
	return false, "unknown", nil
}

func (d *LinuxDetector) detectRegistration(ctx context.Context, atDevice string) (bool, string) {
	if atDevice == "" {
		return false, "unknown"
	}
	for _, command := range []string{"AT+CEREG?", "AT+CREG?"} {
		response, err := d.atProbe.Command(ctx, atDevice, command)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(response, "\n") {
			if strings.Contains(line, "+CEREG:") || strings.Contains(line, "+CREG:") {
				return parseRegistration(line)
			}
		}
	}
	return false, "unknown"
}

func parseRegistration(line string) (bool, string) {
	re := regexp.MustCompile(`:\s*(?:\d+\s*,\s*)?(\d+)`)
	match := re.FindStringSubmatch(line)
	if len(match) < 2 {
		return false, "unknown"
	}
	switch match[1] {
	case "1":
		return true, "registered_home"
	case "5":
		return true, "registered_roaming"
	case "2":
		return false, "searching"
	case "3":
		return false, "registration_denied"
	case "0":
		return false, "not_registered"
	default:
		return false, "unknown"
	}
}

func (d *LinuxDetector) detectLink(ctx context.Context, snapshot *Snapshot) {
	snapshot.IPAddress = ipv4AddressFunc(ctx, snapshot.Interface)
	snapshot.DefaultRoute = hasDefaultRouteFunc(ctx, snapshot.Interface)
	snapshot.Gateway = defaultGatewayFunc(ctx, snapshot.Interface)
	switch snapshot.Mode {
	case config.ModeQMI:
		qmiCurrent := false
		if snapshot.QMIDevice != "" {
			var err error
			qmiCurrent, err = qmiCurrentFunc(ctx, snapshot.QMIDevice)
			if err != nil {
				snapshot.DetectionNotes = appendDetectionNote(snapshot.DetectionNotes, err.Error())
			}
		}
		snapshot.Connected = snapshot.IPAddress != "" && snapshot.DefaultRoute && qmiCurrent
		if snapshot.Connected {
			snapshot.DialStatus = "connected"
		} else {
			snapshot.DialStatus = "failed"
		}
	case config.ModeECM:
		snapshot.ModemIP = d.ecmModemIP(ctx)
		snapshot.LocalIPAddress = snapshot.IPAddress
		snapshot.Connected = snapshot.ModemIP != "" && snapshot.LocalIPAddress != "" && snapshot.DefaultRoute
		if snapshot.Connected {
			snapshot.DialStatus = "connected"
		} else {
			snapshot.DialStatus = "failed"
		}
	default:
		snapshot.Connected = false
		snapshot.DialStatus = "unknown"
	}
}

func (d *LinuxDetector) initializeECM(ctx context.Context, snapshot *Snapshot) {
	if d.ecmInitDone || snapshot.ATDevice == "" {
		return
	}
	const command = "AT+QNETDEVCTL=3,1,1"
	for attempt := 1; attempt <= 3; attempt++ {
		d.logger.Info("initializing ECM module", "at_device", snapshot.ATDevice, "attempt", attempt)
		response, err := d.commandWithTimeout(ctx, snapshot.ATDevice, command, 2*time.Second)
		if err == nil && strings.Contains(response, "OK") {
			d.ecmInitDone = true
			d.logger.Info("ECM module initialized", "at_device", snapshot.ATDevice, "attempt", attempt)
			if err := d.sleep(ctx, 5*time.Second); err != nil {
				snapshot.LastError = err.Error()
			}
			return
		}
		if err != nil {
			d.logger.Info("ECM module initialization command failed", "at_device", snapshot.ATDevice, "attempt", attempt, "error", err)
		} else {
			d.logger.Info("ECM module initialization did not return OK", "at_device", snapshot.ATDevice, "attempt", attempt)
		}
	}
	d.ecmInitDone = true
	snapshot.FaultType = FaultTypeECMInit
	snapshot.LastError = "ECM module initialization failed"
	snapshot.DetectionNotes = appendDetectionNote(snapshot.DetectionNotes, snapshot.LastError)
	if err := d.writeFault("modem ecm initialization failed", snapshot); err != nil {
		d.logger.Error("failed to write ECM initialization fault", "error", err)
	}
}

func (d *LinuxDetector) commandWithTimeout(ctx context.Context, device string, command string, timeout time.Duration) (string, error) {
	if prober, ok := d.atProbe.(ATProberWithTimeout); ok {
		return prober.CommandTimeout(ctx, device, command, timeout)
	}
	return d.atProbe.Command(ctx, device, command)
}

func (d *LinuxDetector) ecmModemIP(ctx context.Context) string {
	if d.atDevice == "" {
		return ""
	}
	response, err := d.atProbe.Command(ctx, d.atDevice, "AT+CGPADDR=1")
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`\+CGPADDR:\s*\d+,"?([^"\s]+)"?`)
	match := re.FindStringSubmatch(response)
	if len(match) < 2 || match[1] == "0.0.0.0" {
		return ""
	}
	return match[1]
}

func (d *LinuxDetector) modemDevicePresent(snapshot Snapshot) bool {
	switch snapshot.Mode {
	case config.ModeECM:
		return pathExists(snapshot.ATDevice) || networkInterfaceExists(d.netPath(snapshot.Interface))
	default:
		return pathExists(snapshot.QMIDevice) || pathExists(snapshot.ATDevice)
	}
}

func (d *LinuxDetector) devicePath(path string) string {
	if filepath.IsAbs(path) {
		return filepath.Join(d.devDir, filepath.Base(path))
	}
	return filepath.Join(d.devDir, path)
}

func (d *LinuxDetector) netPath(name string) string {
	return filepath.Join(d.sysDir, "class", "net", name)
}

func interfaceOperUp(path string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(path, "operstate"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	state := strings.TrimSpace(string(data))
	return state == "up" || state == "unknown", nil
}

func networkInterfaceExists(path string) bool {
	return pathExists(path)
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func appendDetectionNote(existing string, note string) string {
	if existing == "" {
		return note
	}
	return existing + "; " + note
}

func (d *LinuxDetector) writeFault(reason string, snapshot *Snapshot) error {
	if d.cfg.FaultLogPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(d.cfg.FaultLogPath), 0o755); err != nil {
		return err
	}
	line := fmt.Sprintf("%s mode=%s reason=%q last_error=%q\n",
		time.Now().UTC().Format(time.RFC3339),
		snapshot.Mode,
		reason,
		snapshot.LastError,
	)
	file, err := os.OpenFile(d.cfg.FaultLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.WriteString(line)
	return err
}

func ipv4Address(ctx context.Context, iface string) string {
	if iface == "" {
		return ""
	}
	output, err := exec.CommandContext(ctx, "ip", "-4", "addr", "show", "dev", iface).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "inet" {
			return strings.SplitN(fields[1], "/", 2)[0]
		}
	}
	return ""
}

func hasDefaultRoute(ctx context.Context, iface string) bool {
	if iface == "" {
		return false
	}
	output, err := exec.CommandContext(ctx, "ip", "route", "show", "default", "dev", iface).Output()
	return err == nil && bytes.HasPrefix(bytes.TrimSpace(output), []byte("default"))
}

func defaultGateway(ctx context.Context, iface string) string {
	if iface == "" {
		return ""
	}
	output, err := exec.CommandContext(ctx, "ip", "route", "show", "default", "dev", iface).Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(output))
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "via" {
			return fields[i+1]
		}
	}
	return ""
}

func pingGateway(ctx context.Context, iface string, gateway string) bool {
	if iface == "" || gateway == "" {
		return false
	}
	err := exec.CommandContext(ctx, "ping", "-I", iface, "-c", "1", "-W", "2", gateway).Run()
	return err == nil
}

func qmiCurrentSettings(ctx context.Context, qmiDevice string) (bool, error) {
	if qmiDevice == "" {
		return false, nil
	}
	args := []string{"-p", "-d", qmiDevice, "--wds-get-current-settings"}
	if cid := qmiNetworkStateCID(qmiDevice); cid != "" {
		args = append(args, "--client-cid="+cid, "--client-no-release-cid")
	}
	output, err := exec.CommandContext(ctx, "qmicli", args...).CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("QMI current settings failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	text := string(output)
	return firstQMISetting(text, `(?i)IPv4 address:\s*'?([0-9.]+)'?`) != "" &&
		firstQMISetting(text, `(?i)IPv4 gateway address:\s*'?([0-9.]+)'?`) != "", nil
}

func qmiNetworkStateCID(qmiDevice string) string {
	statePath := filepath.Join("/tmp", "qmi-network-state-"+filepath.Base(qmiDevice))
	data, err := os.ReadFile(statePath)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key == "CID" {
			return strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	return ""
}

func firstQMISetting(output string, pattern string) string {
	re := regexp.MustCompile(pattern)
	match := re.FindStringSubmatch(output)
	if len(match) < 2 {
		return ""
	}
	return match[1]
}
