package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// Restart=on-failure: a clean exit (Shutdown) leaves it stopped, a crash brings it back.
//
// The sandbox leaves the daemon five capabilities and the network: CHOWN and DAC_OVERRIDE
// to create the served user's files and hand them over, NET_ADMIN for the TUN device and
// its routes, NET_BIND_SERVICE for the loopback DNS resolver on port 53, and SYS_PTRACE for
// app rules: Xray finds the program behind a connection in /proc/<pid>/fd and exe, which
// the kernel hides from a root without it. Tested against a systemd service on Linux:
// without NET_ADMIN or NET_BIND_SERVICE the tunnel doesn't start, without CHOWN and
// DAC_OVERRIDE a fresh ~/.config/masir can't be made, and without SYS_PTRACE no app rule
// matches. SYS_PTRACE also allows control of other processes; nothing in Masir does that.
const unitTemplate = `[Unit]
Description=masir daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s daemon run --user %d
Restart=on-failure
# The daemon ends its streams and exits on SIGTERM; this only bounds a stop that can't
# finish (a wedged Xray, say), so systemctl stop never waits systemd's 90s default.
TimeoutStopSec=10
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=full
ProtectControlGroups=yes
ProtectKernelModules=yes
CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_NET_ADMIN CAP_NET_BIND_SERVICE CAP_SYS_PTRACE
# /usr is read-only under ProtectSystem=full. The daemon replaces its own binary and the
# geo data beside it when it updates, so that directory stays writable.
ReadWritePaths=-%s

[Install]
WantedBy=multi-user.target
`

func serviceUnit(bin string, uid int) string {
	return fmt.Sprintf(unitTemplate, bin, uid, service.InstallDir())
}

// serviceDefinition is the file systemd reads for bin serving uid.
func serviceDefinition(bin string, uid int) string { return serviceUnit(bin, uid) }

// applyServiceDefinition writes text to the unit and reloads systemd. It restarts the
// service when the file changed, so a new sandbox (capabilities, ProtectSystem) applies
// now instead of at some later reinstall. It must run as root, outside the unit.
func applyServiceDefinition(path, text string, retry bool) error {
	_, err := applyLinuxServiceDefinition(path, text, retry)
	return err
}

type linuxServiceState struct {
	active  bool
	enabled bool
}

func systemctlOK(args ...string) bool {
	return exec.Command("systemctl", args...).Run() == nil
}

func linuxServiceStateNow() linuxServiceState {
	return linuxServiceState{
		active:  systemctlOK("is-active", "--quiet", "masird.service"),
		enabled: systemctlOK("is-enabled", "--quiet", "masird.service"),
	}
}

// withLinuxRollbackError keeps the original failure as the wrapped cause while
// reporting any failure to restore the previous service state.
func withLinuxRollbackError(cause, rollbackErr error) error {
	if rollbackErr == nil {
		return cause
	}
	return fmt.Errorf("%w (rolling back the service definition failed: %v)", cause, rollbackErr)
}

// rollbackLinuxServiceDefinition restores the previous unit (or removes the new one),
// reloads systemd, restores enable/active state, and surfaces every rollback failure.
func rollbackLinuxServiceDefinition(path string, old []byte, hadOld bool, prior linuxServiceState, restoreEnabled bool) (back bool, err error) {
	var errs []error
	if hadOld {
		if err := writeFileAtomic(path, old, 0o644); err != nil {
			errs = append(errs, fmt.Errorf("restore the previous service definition: %w", err))
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove the failed service definition: %w", err))
	}
	if !hadOld {
		if restoreEnabled {
			if err := run("systemctl", "disable", "masird.service"); err != nil {
				errs = append(errs, fmt.Errorf("disable the failed service: %w", err))
			}
		}
		if err := run("systemctl", "daemon-reload"); err != nil {
			errs = append(errs, fmt.Errorf("reload systemd: %w", err))
		}
		if prior.active {
			if err := run("systemctl", "restart", "masird.service"); err != nil {
				errs = append(errs, fmt.Errorf("restart the previous service: %w", err))
			} else {
				back = true
			}
		}
		return back, errors.Join(errs...)
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		errs = append(errs, fmt.Errorf("reload systemd: %w", err))
	}
	if restoreEnabled {
		if prior.enabled {
			if err := run("systemctl", "enable", "masird.service"); err != nil {
				errs = append(errs, fmt.Errorf("enable the previous service: %w", err))
			}
		} else if err := run("systemctl", "disable", "masird.service"); err != nil {
			errs = append(errs, fmt.Errorf("disable the failed service: %w", err))
		}
	}
	if prior.active {
		if err := run("systemctl", "restart", "masird.service"); err != nil {
			errs = append(errs, fmt.Errorf("restart the previous service: %w", err))
		} else {
			back = true
		}
	}
	return back, errors.Join(errs...)
}

func applyLinuxServiceDefinition(path, text string, retry bool) (restarted bool, err error) {
	old, oldErr := os.ReadFile(path)
	hadOld := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
		return false, oldErr
	}
	if hadOld && string(old) == text {
		if !retry {
			return false, nil
		}
		if err := run("systemctl", "daemon-reload"); err != nil {
			return false, err
		}
		if exec.Command("systemctl", "is-active", "--quiet", "masird.service").Run() == nil {
			err := run("systemctl", "restart", "masird.service")
			return err == nil, err
		}
		return false, nil
	}
	prior := linuxServiceState{active: systemctlOK("is-active", "--quiet", "masird.service")}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, []byte(text), 0o644); err != nil {
		return false, err
	}
	fail := func(cause error) (bool, error) {
		back, rb := rollbackLinuxServiceDefinition(path, old, hadOld, prior, false)
		err := withLinuxRollbackError(cause, rb)
		if back { // even if something else of the rollback failed
			err = serviceBackError{err}
		}
		return false, err
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return fail(err)
	}
	if prior.active {
		if err := run("systemctl", "restart", "masird.service"); err != nil {
			return fail(err)
		}
		return true, nil
	}
	return false, nil
}

// writeServiceDefinition writes text atomically only when it differs, and reports whether it did.
func writeServiceDefinition(path, text string) (bool, error) {
	old, _ := os.ReadFile(path)
	if string(old) == text {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, writeFileAtomic(path, []byte(text), 0o644)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func serviceDefinitionPath() string { return service.DefinitionPath() }

func installService(bin, user string) error {
	uid, err := strconv.Atoi(user)
	if err != nil {
		return fail("the service's user must be a uid, not %q", user)
	}
	return installLinuxService(service.DefinitionPath(), serviceUnit(bin, uid))
}

// installLinuxService writes the unit and enables and starts it. A failure after
// writing restores a previous unit or removes the new one, and disables it so an
// installed definition isn't left unenabled or unloaded.
func installLinuxService(path, text string) error {
	old, oldErr := os.ReadFile(path)
	hadOld := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
		return oldErr
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var prior linuxServiceState
	if hadOld {
		prior = linuxServiceStateNow()
	}
	if err := writeFileAtomic(path, []byte(text), 0o644); err != nil {
		return err
	}
	fail := func(cause error) error {
		_, rb := rollbackLinuxServiceDefinition(path, old, hadOld, prior, true)
		return withLinuxRollbackError(cause, rb)
	}
	if err := run("systemctl", "daemon-reload"); err != nil {
		return fail(err)
	}
	if err := run("systemctl", "enable", "masird.service"); err != nil {
		return fail(err)
	}
	if err := run("systemctl", "restart", "masird.service"); err != nil {
		return fail(err)
	}
	return nil
}

func uninstallService() error {
	_ = exec.Command("systemctl", "disable", "--now", "masird.service").Run()
	if err := os.Remove(service.DefinitionPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Drop the fcontext rule labelServiceBinary added; best effort — semanage may be
	// absent, and the rule names a path this removal is about to empty anyway.
	_ = exec.Command("semanage", "fcontext", "-d", service.BinaryPath()).Run()
	return run("systemctl", "daemon-reload")
}

func restartService() error {
	if elevated() {
		return run("systemctl", "restart", "masird.service")
	}
	return sudo("systemctl", "restart", "masird.service")
}
