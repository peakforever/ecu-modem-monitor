package modem

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"
)

func TestWaitReadableReturnsCanceledContext(t *testing.T) {
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fds[0])
	defer syscall.Close(fds[1])

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	readable, err := waitReadable(ctx, fds[0], time.Second)
	if readable {
		t.Fatal("waitReadable() readable = true, want false")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("waitReadable() error = %v, want context.Canceled", err)
	}
}
