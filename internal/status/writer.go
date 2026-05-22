package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"ecu-modem-monitor/internal/modem"
)

type Record struct {
	State          string         `json:"state"`
	Snapshot       modem.Snapshot `json:"snapshot"`
	FailureCount   int            `json:"failure_count"`
	CFUNResetCount int            `json:"cfun_reset_count"`
	LastAction     string         `json:"last_action"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

type Writer struct {
	path string
}

func NewWriter(path string) *Writer {
	return &Writer{path: path}
}

func (w *Writer) Write(record Record) error {
	if err := os.MkdirAll(filepath.Dir(w.path), 0o755); err != nil {
		return err
	}

	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(w.path), ".modem-status-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, w.path)
}
