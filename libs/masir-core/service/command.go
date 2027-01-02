package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// ErrNoAnswer is why a command of the service manager failed that was ended at its limit. It
// says nothing about the service: what was asked for may still happen.
var ErrNoAnswer = errors.New("the system's service manager didn't answer")

// CommandLimit bounds one command of the service manager. Tests shorten it.
var CommandLimit = limits.Action

// Run runs one command of the service manager, such as a Manager gives, which asks nobody:
// whoever runs it has the rights already. It writes what the command said to stdout and
// stderr once the command is done, so the command never holds the terminal. An interrupt
// ends the command, as it would one of the terminal's own.
func Run(ctx context.Context, stdout, stderr io.Writer, argv ...string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	cmd := exec.Command(argv[0], argv[1:]...)
	var out, said []byte
	var err error
	if stdout == stderr {
		out, err = command.CombinedOutput(ctx, CommandLimit, cmd)
	} else {
		out, said, err = separately(ctx, cmd)
	}
	_, _ = stdout.Write(out)
	_, _ = stderr.Write(said)
	if errors.Is(err, command.ErrNoAnswer) {
		return ErrNoAnswer
	}
	return err
}

// separately keeps what the command wrote to stderr apart from what it wrote to stdout.
func separately(ctx context.Context, cmd *exec.Cmd) (out, said []byte, err error) {
	var errs lockedBuffer
	cmd.Stderr = &errs
	out, err = command.Output(ctx, CommandLimit, cmd)
	return out, errs.take(), err
}

// lockedBuffer collects what a command writes, also one that was left behind because the
// system couldn't take it away.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) take() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}
