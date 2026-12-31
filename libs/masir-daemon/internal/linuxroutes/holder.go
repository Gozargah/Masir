package linuxroutes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// holdTables installs rules, which are tables that belong to a running nft process, and returns
// what ends both. ended is closed when the process is gone, which the kernel doesn't tell
// those who watch the firewall. Nobody else can remove such a table. A reload of the system's firewall
// starts with "flush ruleset", and in the milliseconds until the daemon had a table back,
// replies went into the tunnel, where Xray answers them with a reset. It needs Linux 5.12.
//
// The table goes away with the process, which ends when the daemon does: its input closes.
func holdTables(ctx context.Context, tables []string, rules string) (release func(), ended <-chan struct{}, err error) {
	// systemd sends its signal to stop to every process of the service at once. The table
	// has to stay until the daemon has taken the routes away.
	cmd := exec.Command("sh", "-c", `trap "" TERM INT HUP; exec nft -i`)
	// It would write a history of its commands into the home directory.
	cmd.Env = append(os.Environ(), "HOME=/dev/null", "TERM=dumb")
	problems := &lockedBuffer{}
	cmd.Stderr = problems
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	gone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(gone) }()
	release = func() {
		_ = in.Close()
		_ = cmd.Process.Kill()
		<-gone
	}
	if _, err := io.WriteString(in, commandLine(rules)); err != nil {
		release()
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		// The caller removed any other table of this name. An nft or a kernel that doesn't know
		// the owner flag refuses the whole table.
		out, err := exec.CommandContext(ctx, "nft", "list", "tables").Output()
		if err == nil && !slices.ContainsFunc(tables, func(t string) bool { return !listed(out, t) }) {
			return release, gone, nil
		}
		if text := problems.String(); strings.Contains(text, "Error") {
			release()
			return nil, nil, errors.New(strings.TrimSpace(text))
		}
		select {
		case <-ctx.Done():
			release()
			return nil, nil, ctx.Err()
		case <-gone:
			return nil, nil, fmt.Errorf("nft ended: %s", strings.TrimSpace(problems.String()))
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// commandLine is rules as somebody would type them: a command is one line there, and with GNU
// readline a tab completes a word.
func commandLine(rules string) string {
	return strings.NewReplacer("\n", ";", "\t", " ").Replace(strings.TrimSpace(rules)) + "\n"
}

// lockedBuffer collects what a running command writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
