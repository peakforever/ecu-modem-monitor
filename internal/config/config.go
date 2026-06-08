package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

type FileConfig struct {
	Enabled  bool   `json:"enable"`
	ATDevice string `json:"at_device,omitempty"`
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

	var fileCfg FileConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fileCfg); err != nil {
		return Config{}, err
	}
	cfg.Enabled = fileCfg.Enabled
	cfg.ATDevice = fileCfg.ATDevice
	normalize(&cfg)

	if err := Validate(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func StoreATDevice(path string, atDevice string) error {
	fileCfg := FileConfig{}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&fileCfg); err != nil {
			return err
		}
	}

	fileCfg.ATDevice = atDevice
	data, err = json.MarshalIndent(fileCfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mobile-wan-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func Default() Config {
	cfg := Config{
		Enabled:             false,
		Mode:                ModeQMI,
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
