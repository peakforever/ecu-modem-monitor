package modem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type ATProber interface {
	Probe(ctx context.Context, device string) (bool, error)
	Command(ctx context.Context, device string, command string) (string, error)
}

type ATProberWithTimeout interface {
	CommandTimeout(ctx context.Context, device string, command string, timeout time.Duration) (string, error)
}

type SerialATProber struct{}

func (SerialATProber) Probe(ctx context.Context, device string) (bool, error) {
	response, err := runATProbeChild(ctx, device)
	if err != nil {
		return false, err
	}
	return strings.Contains(response, "OK"), nil
}

func (SerialATProber) Command(ctx context.Context, device string, command string) (string, error) {
	return runATCommand(ctx, slog.Default(), device, command, 1200*time.Millisecond)
}

func (SerialATProber) CommandTimeout(ctx context.Context, device string, command string, timeout time.Duration) (string, error) {
	return runATCommand(ctx, slog.Default(), device, command, timeout)
}

const (
	atProbeChildEnv       = "ECU_MODEM_MONITOR_AT_PROBE_CHILD"
	atProbeChildDeviceEnv = "ECU_MODEM_MONITOR_AT_PROBE_DEVICE"
)

func RunATProbeChild(ctx context.Context) int {
	device := os.Getenv(atProbeChildDeviceEnv)
	if device == "" {
		return 2
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	response, err := runATCommand(ctx, logger, device, "AT", 2*time.Second)
	if err != nil {
		return 1
	}
	if strings.Contains(response, "OK") {
		return 0
	}
	return 1
}

func runATProbeChild(ctx context.Context, device string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, exe)
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Env = append(os.Environ(),
		atProbeChildEnv+"=1",
		atProbeChildDeviceEnv+"="+device,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return string(output), err
	}
	return "OK", nil
}

func runATCommand(ctx context.Context, logger *slog.Logger, device string, command string, timeout time.Duration) (string, error) {
	logger.Info("opening AT device", "device", device, "command", command)
	fd, err := syscall.Open(device, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer syscall.Close(fd)

	logger.Info("configuring AT device", "device", device)
	if err := configureSerial(fd); err != nil {
		return "", err
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		return "", err
	}
	logger.Info("writing AT command", "device", device, "command", command)
	if err := writeAll(ctx, fd, []byte(command+"\r"), timeout); err != nil {
		return "", err
	}

	logger.Info("waiting AT response", "device", device, "command", command, "timeout", timeout)
	deadline := time.Now().Add(timeout)
	var response strings.Builder
	buf := make([]byte, 256)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return response.String(), ctx.Err()
		default:
		}

		readable, err := waitReadable(ctx, fd, time.Until(deadline))
		if err != nil {
			return response.String(), err
		}
		if !readable {
			continue
		}

		n, err := syscall.Read(fd, buf)
		if n > 0 {
			response.Write(buf[:n])
			text := response.String()
			if strings.Contains(text, "\nOK") || strings.Contains(text, "\rOK") || strings.Contains(text, "ERROR") {
				logger.Info("AT response received", "device", device, "command", command)
				return text, nil
			}
		}
		if err == nil {
			continue
		}
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
			continue
		}
		return response.String(), err
	}
	if response.Len() == 0 {
		return "", fmt.Errorf("%s did not respond to %s", device, command)
	}
	logger.Info("AT response read timed out with partial response", "device", device, "command", command)
	return response.String(), nil
}

func waitReadable(ctx context.Context, fd int, timeout time.Duration) (bool, error) {
	if timeout <= 0 {
		return false, nil
	}
	const contextPollInterval = 100 * time.Millisecond
	if timeout > contextPollInterval {
		timeout = contextPollInterval
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	default:
	}
	var readfds syscall.FdSet
	fdSet(fd, &readfds)
	timeval := syscall.NsecToTimeval(timeout.Nanoseconds())
	n, err := syscall.Select(fd+1, &readfds, nil, nil, &timeval)
	if err != nil {
		if errors.Is(err, syscall.EINTR) {
			return false, nil
		}
		return false, err
	}
	return n > 0 && fdIsSet(fd, &readfds), nil
}

func fdSet(fd int, set *syscall.FdSet) {
	index, bit := fdSetIndex(fd)
	set.Bits[index] |= 1 << bit
}

func fdIsSet(fd int, set *syscall.FdSet) bool {
	index, bit := fdSetIndex(fd)
	return set.Bits[index]&(1<<bit) != 0
}

func fdSetIndex(fd int) (int, uint) {
	bitsPerWord := uint(unsafe.Sizeof(syscall.FdSet{}.Bits[0]) * 8)
	return fd / int(bitsPerWord), uint(fd) % bitsPerWord
}

func configureSerial(fd int) error {
	var term syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCGETS), uintptr(unsafe.Pointer(&term))); errno != 0 {
		return errno
	}

	term.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	term.Oflag &^= syscall.OPOST
	term.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	term.Cflag &^= syscall.CSIZE | syscall.PARENB | syscall.CSTOPB
	term.Cflag |= syscall.CS8 | syscall.CREAD | syscall.CLOCAL | syscall.B115200
	term.Cc[syscall.VMIN] = 0
	term.Cc[syscall.VTIME] = 0

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TCSETS), uintptr(unsafe.Pointer(&term))); errno != 0 {
		return errno
	}
	return nil
}

func writeAll(ctx context.Context, fd int, data []byte, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	written := 0
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		n, err := syscall.Write(fd, data[written:])
		if err == nil {
			written += n
			if written == len(data) {
				return nil
			}
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		return err
	}
	return fmt.Errorf("write AT command timed out")
}
