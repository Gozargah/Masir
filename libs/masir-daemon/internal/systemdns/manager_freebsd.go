package systemdns

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	helper "github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// handoverEntry is the name resolvconf(8) keeps the tunnel's resolver under while an update
// replaces the daemon. Xray removes its own entry with the interface.
const handoverEntry = "masir-update"

// Manager has the machine-wide right to change the system's DNS while a tunnel runs. Xray
// makes the changes; the Manager keeps anybody else from undoing them.
type Manager struct {
	unlock func()
}

func New() (*Manager, error) { return &Manager{}, nil }

func (m *Manager) acquire() error {
	if m.unlock != nil {
		return nil
	}
	unlock, err := lockFile(paths.PrivilegedRunDir, "dns.lock", 0, 0o755)
	if err == nil {
		m.unlock = unlock
	}
	return err
}

func (m *Manager) release() {
	if m.unlock != nil {
		m.unlock()
		m.unlock = nil
	}
}

// Recover removes what a daemon that is gone left behind. It is ErrInUse while another
// process has a tunnel, or is about to.
func (m *Manager) Recover() error { return m.recover(false) }

// Adopt is Recover for a daemon that takes the DNS over from the one before it, which left
// it in place. Without a Start afterwards, Recover removes that.
func (m *Manager) Adopt() error { return m.recover(true) }

func (m *Manager) recover(keepDNS bool) error {
	if m.unlock == nil {
		if err := m.acquire(); err != nil {
			return err
		}
		defer m.release()
	}
	return removeStale(context.Background(), keepDNS)
}

// Start is for right before Xray opens the TUN. Stop or Leave ends it.
func (m *Manager) Start(ctx context.Context) error {
	if err := m.acquire(); err != nil {
		return err
	}
	if err := EnsureEscapeFIB(ctx); err != nil {
		m.release()
		return err
	}
	if !tunnelsUp() { // a daemon that was killed long ago may have left routes there
		clearEscapeFIB(ctx)
	}
	return nil
}

// Started removes what the previous daemon left for this one. The TUN has an entry of its
// own by now.
func (m *Manager) Started(ctx context.Context) error {
	entries, err := command(ctx, "resolvconf", "-i")
	if err != nil || !strings.Contains(" "+strings.Join(strings.Fields(entries), " ")+" ", " "+handoverEntry+" ") {
		return nil // none, or no list to read
	}
	_, err = command(ctx, "resolvconf", "-f", "-d", handoverEntry)
	return err
}

// Stop is for after Xray closed the TUN.
func (m *Manager) Stop() { m.release() }

// Leave keeps names going to server after Xray took its own entry back, for the daemon that
// starts next to Adopt. Until then nothing answers there, which is the point: the network's
// own resolver would be asked outside the tunnel.
func (m *Manager) Leave(server string) error {
	cmd := exec.Command("resolvconf", "-a", handoverEntry, "-x")
	cmd.Stdin = strings.NewReader("nameserver " + server + "\n")
	if out, err := helper.CombinedOutput(context.Background(), commandLimit, cmd); err != nil {
		return fmt.Errorf("resolvconf -a %s: %w: %s", handoverEntry, err, strings.TrimSpace(string(out)))
	}
	return nil
}
