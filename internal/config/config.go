package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

const (
	ModeQMI = "qmi"
	ModeECM = "ecm"
)

type Config struct {
	Enabled             bool          `json:"enable"`
	Mode                string        `json:"mode"`
	ATDevice            string        `json:"at_device"`
	QMIDevice           string        `json:"qmi_device"`
	NetworkInterface    string        `json:"network_interface"`
	PollInterval        time.Duration `json:"-"`
	PollIntervalSeconds int           `json:"poll_interval_seconds"`
	FaultLogPath        string        `json:"fault_log_path"`
	CFUNResetAfter      int           `json:"cfun_reset_after"`
}

func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, err
	}

	var fileCfg struct {
		Enabled bool `json:"enable"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fileCfg); err != nil {
		return Config{}, err
	}
	cfg.Enabled = fileCfg.Enabled
	normalize(&cfg)

	if err := Validate(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func Default() Config {
	cfg := Config{
		Enabled:             false,
		Mode:                ModeQMI,
		ATDevice:            "/dev/ttyUSB2",
		QMIDevice:           "/dev/cdc-wdm0",
		NetworkInterface:    "wwan0",
		PollIntervalSeconds: 20,
		FaultLogPath:        "/var/log/ecu-modem-monitor/fault.log",
		CFUNResetAfter:      15,
	}
	normalize(&cfg)
	return cfg
}

func Validate(cfg Config) error {
	if cfg.Mode != ModeQMI && cfg.Mode != ModeECM {
		return fmt.Errorf("unsupported modem mode %q", cfg.Mode)
	}
	if cfg.PollInterval <= 0 {
		return errors.New("poll_interval_seconds must be greater than zero")
	}
	if cfg.CFUNResetAfter < 1 {
		return errors.New("cfun_reset_after must be greater than zero")
	}
	return nil
}

func normalize(cfg *Config) {
	if cfg.Mode == "" {
		cfg.Mode = ModeQMI
	}
	if cfg.ATDevice == "" {
		cfg.ATDevice = "/dev/ttyUSB2"
	}
	if cfg.QMIDevice == "" {
		cfg.QMIDevice = "/dev/cdc-wdm0"
	}
	if cfg.NetworkInterface == "" {
		cfg.NetworkInterface = "wwan0"
	}
	if cfg.PollIntervalSeconds == 0 {
		cfg.PollIntervalSeconds = 20
	}
	cfg.PollInterval = time.Duration(cfg.PollIntervalSeconds) * time.Second
	if cfg.FaultLogPath == "" {
		cfg.FaultLogPath = "/var/log/ecu-modem-monitor/fault.log"
	}
	if cfg.CFUNResetAfter == 0 {
		cfg.CFUNResetAfter = 15
	}
}
