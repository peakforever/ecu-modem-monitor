package recovery

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
)

const (
	ActionNone       = "none"
	ActionRedial     = "redial"
	ActionQMIDial    = "qmi_dial"
	ActionCFUNReset  = "cfun_reset"
	ActionCFUNCycle  = "cfun_cycle"
	ActionCFUNFlight = "cfun_flight_cycle"
	ActionFaultLog   = "fault_log"
)

type Input struct {
	State        string
	Snapshot     modem.Snapshot
	FailureCount int
}

type Engine struct {
	cfg            config.Config
	logger         *slog.Logger
	atProber       modem.ATProber
	commandRunner  func(context.Context, []string) error
	commandOutput  func(context.Context, []string) (string, error)
	lookPath       func(string) (string, error)
	writeFile      func(string, []byte, os.FileMode) error
	sleep          func(time.Duration)
	qmiProfilePath string
}

type qmiSettings struct {
	IPAddress    string
	PrefixLength string
	Gateway      string
	PrimaryDNS   string
	SecondaryDNS string
	MTU          string
}

func NewEngine(cfg config.Config, logger *slog.Logger) *Engine {
	return &Engine{
		cfg:            cfg,
		logger:         logger,
		atProber:       modem.SerialATProber{},
		commandRunner:  runCommand,
		commandOutput:  runCommandOutput,
		lookPath:       exec.LookPath,
		writeFile:      os.WriteFile,
		sleep:          time.Sleep,
		qmiProfilePath: "/run/ecu-modem-monitor/qmi-network.conf",
	}
}

func (e *Engine) Recover(ctx context.Context, input Input) (string, error) {
	if input.State == "Disabled" || input.State == "Connected" {
		return ActionNone, nil
	}

	switch input.Snapshot.Mode {
	case config.ModeQMI:
		return e.recoverCellular(ctx, input)
	case config.ModeECM:
		return e.recoverCellular(ctx, input)
	default:
		return ActionNone, nil
	}
}

func (e *Engine) recoverCellular(ctx context.Context, input Input) (string, error) {
	if input.Snapshot.FaultType == modem.FaultTypeModemHardware {
		return ActionNone, nil
	}
	if input.FailureCount >= e.cfg.CFUNResetAfter {
		return e.cfunReset(ctx, input)
	}
	switch input.Snapshot.FaultType {
	case modem.FaultTypeSIM:
		return e.cfunCycle(ctx, input)
	case modem.FaultTypeMobileNetwork:
		return e.cfunFlightCycle(ctx, input)
	case modem.FaultTypeLocalNetwork:
		return ActionRedial, e.dialECM(ctx, input.Snapshot.Interface)
	case modem.FaultTypeQMIDial:
		return ActionQMIDial, e.dialQMI(ctx, input.Snapshot)
	case modem.FaultTypeECMInit:
		return ActionNone, nil
	}
	if input.Snapshot.SIMStatus != "ready" {
		return e.cfunCycle(ctx, input)
	}
	if input.Snapshot.Mode == config.ModeQMI {
		return ActionQMIDial, e.dialQMI(ctx, input.Snapshot)
	}
	if input.Snapshot.ModemIP == "" {
		return e.cfunFlightCycle(ctx, input)
	}
	if !input.Snapshot.Connected && (input.Snapshot.LocalIPAddress == "" || !input.Snapshot.DefaultRoute) {
		return ActionRedial, e.dialECM(ctx, input.Snapshot.Interface)
	}
	return ActionNone, nil
}

func (e *Engine) dialECM(ctx context.Context, iface string) error {
	if iface == "" {
		return fmt.Errorf("ECM dial failed: network interface is empty")
	}
	if err := e.commandRunner(ctx, []string{"ip", "link", "set", "dev", iface, "up"}); err != nil {
		return err
	}
	if _, err := e.lookPath("udhcpc"); err == nil {
		return e.commandRunner(ctx, []string{"udhcpc", "-i", iface, "-q", "-n"})
	}
	if _, err := e.lookPath("dhclient"); err == nil {
		return e.commandRunner(ctx, []string{"dhclient", "-1", iface})
	}
	return fmt.Errorf("ECM dial failed: no DHCP client found for %s", iface)
}

func (e *Engine) dialQMI(ctx context.Context, snapshot modem.Snapshot) error {
	if snapshot.QMIDevice == "" {
		return fmt.Errorf("QMI dial failed: QMI device is empty")
	}
	if snapshot.Interface == "" {
		return fmt.Errorf("QMI dial failed: network interface is empty")
	}
	rawIPPath := filepath.Join("/sys/class/net", snapshot.Interface, "qmi/raw_ip")
	if err := e.writeFile(rawIPPath, []byte("Y\n"), 0o644); err != nil {
		return fmt.Errorf("QMI dial failed: enable raw IP on %s: %w", snapshot.Interface, err)
	}
	if err := e.writeQMINetworkProfile(); err != nil {
		return err
	}
	networkStartArgs := []string{"qmi-network", "--profile=" + e.qmiProfilePath, snapshot.QMIDevice, "start"}
	alreadyStarted := false
	if err := e.commandRunner(ctx, networkStartArgs); err != nil {
		if !isQMINetworkAlreadyStarted(err) {
			return err
		}
		alreadyStarted = true
		e.logger.Info("QMI network session already exists, reusing it", "qmi_device", snapshot.QMIDevice)
	}
	output, err := e.qmiCurrentSettings(ctx, snapshot.QMIDevice)
	if alreadyStarted && err != nil && ctx.Err() == nil {
		e.logger.Info("QMI network state is stale, cleaning it before redial", "qmi_device", snapshot.QMIDevice)
		stopArgs := []string{"qmi-network", "--profile=" + e.qmiProfilePath, snapshot.QMIDevice, "stop"}
		if stopErr := e.commandRunner(ctx, stopArgs); stopErr != nil {
			e.logger.Info("QMI stale session cleanup returned an error, retrying start", "qmi_device", snapshot.QMIDevice, "error", stopErr)
		}
		if removeErr := os.Remove(qmiNetworkStatePath(snapshot.QMIDevice)); removeErr != nil && !os.IsNotExist(removeErr) {
			return fmt.Errorf("QMI dial failed: remove stale qmi-network state: %w", removeErr)
		}
		if startErr := e.commandRunner(ctx, networkStartArgs); startErr != nil {
			return startErr
		}
		output, err = e.qmiCurrentSettings(ctx, snapshot.QMIDevice)
	}
	if err != nil {
		return err
	}
	settings := parseQMISettings(output)
	if settings.IPAddress == "" || settings.Gateway == "" {
		return fmt.Errorf("QMI dial failed: incomplete QMI settings")
	}
	prefix := settings.PrefixLength
	if prefix == "" {
		prefix = "32"
	}
	if err := e.commandRunner(ctx, []string{"ip", "link", "set", "dev", snapshot.Interface, "up"}); err != nil {
		return err
	}
	if err := e.commandRunner(ctx, []string{"ip", "addr", "flush", "dev", snapshot.Interface}); err != nil {
		return err
	}
	if err := e.commandRunner(ctx, []string{"ip", "addr", "add", settings.IPAddress + "/" + prefix, "dev", snapshot.Interface}); err != nil {
		return err
	}
	if err := e.commandRunner(ctx, []string{"ip", "route", "replace", "default", "via", settings.Gateway, "dev", snapshot.Interface}); err != nil {
		return err
	}
	if settings.MTU != "" {
		if err := e.commandRunner(ctx, []string{"ip", "link", "set", "dev", snapshot.Interface, "mtu", settings.MTU}); err != nil {
			return err
		}
	}
	return e.configureRuntimeDNS(ctx, snapshot.Interface, settings)
}

func isQMINetworkAlreadyStarted(err error) bool {
	return err != nil && strings.Contains(err.Error(), "cannot re-start network, PDH already exists")
}

func (e *Engine) qmiCurrentSettings(ctx context.Context, qmiDevice string) (string, error) {
	settingsArgs := []string{"qmicli", "-p", "-d", qmiDevice, "--wds-get-current-settings"}
	if cid := qmiNetworkCID(qmiDevice); cid != "" {
		settingsArgs = append(settingsArgs, "--client-cid="+cid, "--client-no-release-cid")
	}
	return e.commandOutput(ctx, settingsArgs)
}

func qmiNetworkCID(qmiDevice string) string {
	data, err := os.ReadFile(qmiNetworkStatePath(qmiDevice))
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

func qmiNetworkStatePath(qmiDevice string) string {
	return filepath.Join("/tmp", "qmi-network-state-"+filepath.Base(qmiDevice))
}

func (e *Engine) writeQMINetworkProfile() error {
	if err := os.MkdirAll(filepath.Dir(e.qmiProfilePath), 0o755); err != nil {
		return fmt.Errorf("QMI dial failed: create qmi-network profile directory: %w", err)
	}
	if err := e.writeFile(e.qmiProfilePath, []byte("IP_TYPE=4\nPROXY=yes\n"), 0o600); err != nil {
		return fmt.Errorf("QMI dial failed: write qmi-network profile: %w", err)
	}
	return nil
}

func (e *Engine) cfunCycle(ctx context.Context, input Input) (string, error) {
	if input.Snapshot.ATDevice == "" {
		return ActionFaultLog, e.writeFault(input, "CFUN cycle requested but AT port was not found")
	}
	if _, err := e.atProber.Command(ctx, input.Snapshot.ATDevice, "AT+CFUN=0"); err != nil {
		return ActionCFUNCycle, err
	}
	e.sleep(5 * time.Second)
	_, err := e.atProber.Command(ctx, input.Snapshot.ATDevice, "AT+CFUN=1")
	return ActionCFUNCycle, err
}

func (e *Engine) cfunFlightCycle(ctx context.Context, input Input) (string, error) {
	if input.Snapshot.ATDevice == "" {
		return ActionFaultLog, e.writeFault(input, "CFUN flight cycle requested but AT port was not found")
	}
	if _, err := e.atProber.Command(ctx, input.Snapshot.ATDevice, "AT+CFUN=4"); err != nil {
		return ActionCFUNFlight, err
	}
	e.sleep(5 * time.Second)
	_, err := e.atProber.Command(ctx, input.Snapshot.ATDevice, "AT+CFUN=1")
	return ActionCFUNFlight, err
}

func (e *Engine) cfunReset(ctx context.Context, input Input) (string, error) {
	return e.sendAT(ctx, input, ActionCFUNReset, "AT+CFUN=1,1")
}

func (e *Engine) sendAT(ctx context.Context, input Input, action string, command string) (string, error) {
	if input.Snapshot.ATDevice == "" {
		if err := e.writeFault(input, command+" requested but AT port was not found"); err != nil {
			return ActionFaultLog, err
		}
		return ActionFaultLog, nil
	}
	_, err := e.atProber.Command(ctx, input.Snapshot.ATDevice, command)
	return action, err
}

func (e *Engine) writeFault(input Input, reason string) error {
	e.logger.Error("modem recovery fault",
		"state", input.State,
		"mode", input.Snapshot.Mode,
		"failure_count", input.FailureCount,
		"reason", reason,
		"last_error", input.Snapshot.LastError,
	)
	return nil
}

func (e *Engine) configureRuntimeDNS(ctx context.Context, iface string, settings qmiSettings) error {
	servers := qmiDNSServers(settings)
	if len(servers) == 0 {
		return nil
	}
	if _, err := e.lookPath("resolvectl"); err == nil {
		args := append([]string{"resolvectl", "dns", iface}, servers...)
		if err := e.commandRunner(ctx, args); err != nil {
			return fmt.Errorf("QMI dial failed: configure system DNS: %w", err)
		}
		if err := e.commandRunner(ctx, []string{"resolvectl", "domain", iface, "~."}); err != nil {
			return fmt.Errorf("QMI dial failed: configure DNS routing domain: %w", err)
		}
		return nil
	}
	if _, err := e.lookPath("systemd-resolve"); err == nil {
		for _, server := range servers {
			if err := e.commandRunner(ctx, []string{"systemd-resolve", "--interface=" + iface, "--set-dns=" + server}); err != nil {
				return fmt.Errorf("QMI dial failed: configure system DNS: %w", err)
			}
		}
		if err := e.commandRunner(ctx, []string{"systemd-resolve", "--interface=" + iface, "--set-domain=~."}); err != nil {
			return fmt.Errorf("QMI dial failed: configure DNS routing domain: %w", err)
		}
		return nil
	}
	return fmt.Errorf("QMI dial failed: neither resolvectl nor systemd-resolve was found")
}

func qmiDNSServers(settings qmiSettings) []string {
	var servers []string
	if settings.PrimaryDNS != "" {
		servers = append(servers, settings.PrimaryDNS)
	}
	if settings.SecondaryDNS != "" {
		servers = append(servers, settings.SecondaryDNS)
	}
	return servers
}

func parseQMISettings(output string) qmiSettings {
	return qmiSettings{
		IPAddress:    firstQMIValue(output, `(?i)IPv4 address:\s*'?([0-9.]+)'?`),
		PrefixLength: firstQMIValue(output, `(?i)IPv4 subnet mask:\s*'?([0-9.]+)'?`),
		Gateway:      firstQMIValue(output, `(?i)IPv4 gateway address:\s*'?([0-9.]+)'?`),
		PrimaryDNS:   firstQMIValue(output, `(?i)IPv4 primary DNS:\s*'?([0-9.]+)'?`),
		SecondaryDNS: firstQMIValue(output, `(?i)IPv4 secondary DNS:\s*'?([0-9.]+)'?`),
		MTU:          firstQMIValue(output, `(?i)MTU:\s*'?([0-9]+)'?`),
	}
}

func firstQMIValue(output string, pattern string) string {
	re := regexp.MustCompile(pattern)
	match := re.FindStringSubmatch(output)
	if len(match) < 2 {
		return ""
	}
	if strings.Count(match[1], ".") == 3 && strings.Contains(pattern, "subnet mask") {
		return maskToPrefix(match[1])
	}
	return match[1]
}

func maskToPrefix(mask string) string {
	parts := strings.Split(mask, ".")
	if len(parts) != 4 {
		return ""
	}
	prefix := 0
	for _, part := range parts {
		switch part {
		case "255":
			prefix += 8
		case "254":
			prefix += 7
		case "252":
			prefix += 6
		case "248":
			prefix += 5
		case "240":
			prefix += 4
		case "224":
			prefix += 3
		case "192":
			prefix += 2
		case "128":
			prefix++
		case "0":
		default:
			return ""
		}
	}
	return fmt.Sprint(prefix)
}

func runCommand(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func runCommandOutput(ctx context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return "", nil
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}
