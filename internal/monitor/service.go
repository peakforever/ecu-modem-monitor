package monitor

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"ecu-modem-monitor/internal/config"
	"ecu-modem-monitor/internal/modem"
	"ecu-modem-monitor/internal/recovery"
	"ecu-modem-monitor/internal/status"
)

const detectTimeout = 30 * time.Second

type Service struct {
	cfg          config.Config
	detector     modem.Detector
	recoverer    Recoverer
	writer       *status.Writer
	stateMachine *StateMachine
	logger       *slog.Logger
	readOnly     bool
	configPath   string
	failureCount int
	cfunResets   int
}

type Recoverer interface {
	Recover(context.Context, recovery.Input) (string, error)
}

func NewService(cfg config.Config, detector modem.Detector, recoverer Recoverer, writer *status.Writer, stateMachine *StateMachine, logger *slog.Logger) *Service {
	return &Service{
		cfg:          cfg,
		detector:     detector,
		recoverer:    recoverer,
		writer:       writer,
		stateMachine: stateMachine,
		logger:       logger,
	}
}

func (s *Service) SetReadOnly(readOnly bool) {
	s.readOnly = readOnly
}

func (s *Service) SetConfigPath(path string) {
	s.configPath = path
}

func (s *Service) Run(ctx context.Context) error {
	s.logger.Info("modem monitor started", "poll_interval", s.cfg.PollInterval, "readonly", s.readOnly)
	if err := s.RunOnce(ctx); err != nil {
		s.logger.Error("monitor iteration failed", "error", err)
	}

	for {
		interval := s.nextPollInterval()
		timer := time.NewTimer(interval)
		s.logger.Info("waiting for next monitor iteration", "interval", interval, "failure_count", s.failureCount)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
			if err := s.RunOnce(ctx); err != nil {
				s.logger.Error("monitor iteration failed", "error", err)
			}
		}
	}
}

func (s *Service) nextPollInterval() time.Duration {
	interval := s.cfg.PollInterval
	if s.failureCount > 0 {
		interval = time.Duration(s.failureCount+1) * s.cfg.PollInterval
	}
	return interval
}

func (s *Service) RunOnce(ctx context.Context) error {
	s.logger.Info("monitor iteration started")
	detectCtx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()

	snapshot, err := s.detector.Detect(detectCtx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			s.logger.Error("modem detection timed out", "timeout", detectTimeout)
		}
		return err
	}

	if snapshot.Enabled && !snapshot.Connected {
		s.failureCount++
	} else {
		s.failureCount = 0
		s.cfunResets = 0
	}

	state := s.stateMachine.Next(snapshot, s.failureCount, s.cfg.CFUNResetAfter)
	action := recovery.ActionNone
	if s.readOnly {
		if state != StateDisabled && state != StateConnected {
			s.logger.Info("recovery skipped in read-only mode", "state", state)
		}
	} else {
		var err error
		action, err = s.recoverer.Recover(ctx, recovery.Input{
			State:        string(state),
			Snapshot:     snapshot,
			FailureCount: s.failureCount,
		})
		if err != nil {
			s.logger.Error("recovery failed", "state", state, "action", action, "error", err)
			snapshot.LastError = err.Error()
		} else if action == recovery.ActionQMIDial || action == recovery.ActionRedial {
			verified, verifyErr := s.detectAfterRecovery(ctx)
			if verifyErr != nil {
				s.logger.Error("post-recovery detection failed", "action", action, "error", verifyErr)
			} else {
				snapshot = verified
				if snapshot.Enabled && snapshot.Connected {
					s.failureCount = 0
					s.cfunResets = 0
				}
				state = s.stateMachine.Next(snapshot, s.failureCount, s.cfg.CFUNResetAfter)
			}
		}
		if action == recovery.ActionCFUNReset {
			s.failureCount = 0
			s.cfunResets++
			state = s.stateMachine.Next(snapshot, s.failureCount, s.cfg.CFUNResetAfter)
		}
	}

	s.storeDetectedATDevice(snapshot)

	record := status.Record{
		State:          string(state),
		Snapshot:       snapshot,
		FailureCount:   s.failureCount,
		CFUNResetCount: s.cfunResets,
		LastAction:     action,
		UpdatedAt:      time.Now().UTC(),
	}
	if err := s.writer.Write(record); err != nil {
		return err
	}

	s.logger.Info("modem status updated", "state", state, "mode", snapshot.Mode, "interface", snapshot.Interface, "connected", snapshot.Connected, "failure_count", s.failureCount, "cfun_reset_count", s.cfunResets, "action", action)
	return nil
}

func (s *Service) detectAfterRecovery(ctx context.Context) (modem.Snapshot, error) {
	s.logger.Info("verifying network after recovery")
	detectCtx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()
	return s.detector.Detect(detectCtx)
}

func (s *Service) storeDetectedATDevice(snapshot modem.Snapshot) {
	if s.configPath == "" || snapshot.ATDevice == "" || snapshot.ATDevice == s.cfg.ATDevice {
		return
	}
	if err := config.StoreATDevice(s.configPath, snapshot.ATDevice); err != nil {
		s.logger.Error("store detected AT device failed", "path", s.configPath, "at_device", snapshot.ATDevice, "error", err)
		return
	}
	s.cfg.ATDevice = snapshot.ATDevice
	s.logger.Info("stored detected AT device", "path", s.configPath, "at_device", snapshot.ATDevice)
}
