package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
	"ecu-modem-monitor/internal/monitor"
	"ecu-modem-monitor/internal/recovery"
	"ecu-modem-monitor/internal/status"
)

const (
	defaultConfigPath = "/etc/ecu/mobile-wan.json"
	defaultStatusPath = "/run/ecu/modem-monitor/modem-status.json"
)

var version = "dev"

func main() {
	if os.Getenv("ECU_MODEM_MONITOR_AT_PROBE_CHILD") == "1" {
		os.Exit(modem.RunATProbeChild(context.Background()))
	}

	configPath := flag.String("config", defaultConfigPath, "path to modem monitor configuration")
	statusPath := flag.String("status", defaultStatusPath, "path to modem status output")
	once := flag.Bool("once", false, "run one monitor iteration and exit")
	readOnly := flag.Bool("readonly", false, "monitor without running recovery actions")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load config", "path", *configPath, "error", err)
		os.Exit(1)
	}
	logger.Info("config loaded", "path", *configPath, "enable", cfg.Enabled)

	detector := modem.NewLinuxDetector(cfg)
	detector.SetLogger(logger)
	recoverer := recovery.NewEngine(cfg, logger)
	writer := status.NewWriter(*statusPath)
	stateMachine := monitor.NewStateMachine()
	service := monitor.NewService(cfg, detector, recoverer, writer, stateMachine, logger)
	service.SetReadOnly(*readOnly)
	service.SetConfigPath(*configPath)

	if *once {
		if err := service.RunOnce(ctx); err != nil {
			logger.Error("monitor iteration failed", "error", err)
			os.Exit(1)
		}
		return
	}

	if err := service.Run(ctx); err != nil {
		logger.Error("monitor stopped", "error", err)
		os.Exit(1)
	}

	time.Sleep(100 * time.Millisecond)
}
