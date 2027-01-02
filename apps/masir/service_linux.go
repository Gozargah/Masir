package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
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

// linuxService is masir's service under one init system: the manager that runs it, and the
// definition that manager reads.
type linuxService struct {
	service.Manager
	definition func(bin string, uid int) string
}

var (
	systemdService = linuxService{service.Systemd{}, serviceUnit}
	openrcService  = linuxService{service.OpenRC{}, openrcScript}
)

// currentLinuxService is the service of the init system that runs here.
func currentLinuxService() (linuxService, error) {
	switch m := service.Current().(type) {
	case service.Systemd:
		return systemdService, nil
	case service.OpenRC:
		return openrcService, nil
	case nil:
		return linuxService{}, noService(callingUser())
	default:
		return linuxService{}, fmt.Errorf("masir has no service definition for %s", m.Name())
	}
}

// do runs one of the manager's commands, if it needs one for the step.
func (s linuxService) do(argv []string) error {
	if len(argv) == 0 {
		return nil
	}
	return run(argv[0], argv[1:]...)
}

// serviceDefinition is the file the init system reads for bin serving uid, or "" when
// there is no init system to read one.
func serviceDefinition(bin string, uid int) string {
	s, err := currentLinuxService()
	if err != nil {
		return ""
	}
	return s.definition(bin, uid)
}

// applyServiceDefinition writes text to the definition and has the init system read it. It
// restarts the service when the file changed, so a new sandbox (capabilities,
// ProtectSystem) applies now instead of at some later reinstall. It must run as root,
// outside the service.
func applyServiceDefinition(path, text string, retry bool) error {
	_, err := replaceServiceDefinition(path, text, retry)
	return err
}

func replaceServiceDefinition(path, text string, retry bool) (restarted bool, err error) {
	s, err := currentLinuxService()
	if err != nil {
		return false, err
	}
	return s.apply(path, text, retry)
}

type linuxServiceState struct {
	active  bool
	enabled bool
}

// withLinuxRollbackError keeps the original failure as the wrapped cause while
// reporting any failure to restore the previous service state.
func withLinuxRollbackError(cause, rollbackErr error) error {
	if rollbackErr == nil {
		return cause
	}
	return fmt.Errorf("%w (rolling back the service definition failed: %v)", cause, rollbackErr)
}

// rollback restores the previous definition (or removes the new one), has the manager read
// it, restores enable/active state, and surfaces every rollback failure. back reports
// whether the service was started again, whatever else failed.
func (s linuxService) rollback(path string, old []byte, hadOld bool, prior linuxServiceState, restoreEnabled bool) (back bool, err error) {
	var errs []error
	silent := false // a manager that stopped answering isn't asked again; the files still go back
	try := func(what string, argv []string) bool {
		if silent {
			return false
		}
		err := s.do(argv)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", what, err))
			silent = errors.Is(err, service.ErrNoAnswer)
		}
		return err == nil
	}
	reload := func() { try("reload "+s.Name(), s.Reload()) }
	if hadOld {
		if err := writeFileAtomic(path, old, s.DefinitionMode()); err != nil {
			errs = append(errs, fmt.Errorf("restore the previous service definition: %w", err))
		}
		reload()
		if restoreEnabled && prior.enabled {
			try("enable the previous service", s.Enable())
		} else if restoreEnabled {
			try("disable the failed service", s.Disable())
		}
	} else {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove the failed service definition: %w", err))
		}
		if restoreEnabled {
			try("disable the failed service", s.Disable())
		}
		reload()
	}
	if prior.active {
		back = try("restart the previous service", s.Restart())
	}
	return back, errors.Join(errs...)
}

// apply replaces the definition when text differs, and reports whether it restarted the
// service. retry reloads and restarts it for an unchanged definition too.
func (s linuxService) apply(path, text string, retry bool) (restarted bool, err error) {
	old, oldErr := os.ReadFile(path)
	hadOld := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
		return false, oldErr
	}
	if hadOld && string(old) == text {
		if !retry {
			return false, nil
		}
		if err := s.do(s.Reload()); err != nil {
			return false, err
		}
		if s.Active() {
			err := s.do(s.Restart())
			return err == nil, err
		}
		return false, nil
	}
	prior := linuxServiceState{active: s.Active()}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, []byte(text), s.DefinitionMode()); err != nil {
		return false, err
	}
	fail := func(cause error) (bool, error) {
		back, rb := s.rollback(path, old, hadOld, prior, false)
		err := withLinuxRollbackError(cause, rb)
		if back { // even if something else of the rollback failed
			err = serviceBackError{err}
		}
		return false, err
	}
	if err := s.do(s.Reload()); err != nil {
		return fail(err)
	}
	if prior.active {
		if err := s.do(s.Restart()); err != nil {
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
	s, err := currentLinuxService()
	if err != nil {
		return err
	}
	return s.install(s.DefinitionPath(), s.definition(bin, uid))
}

// install writes the definition and enables and starts the service. A failure after
// writing restores a previous definition or removes the new one, and disables it so an
// installed definition isn't left unenabled or unloaded.
func (s linuxService) install(path, text string) error {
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
		prior = linuxServiceState{active: s.Active(), enabled: s.Enabled()}
	}
	if err := writeFileAtomic(path, []byte(text), s.DefinitionMode()); err != nil {
		return err
	}
	for _, argv := range [][]string{s.Reload(), s.Enable(), s.Restart()} {
		if err := s.do(argv); err != nil {
			_, rb := s.rollback(path, old, hadOld, prior, true)
			return withLinuxRollbackError(err, rb)
		}
	}
	return nil
}

func uninstallService() error {
	s, err := currentLinuxService()
	if err != nil {
		return err
	}
	return s.uninstall(s.DefinitionPath())
}

// uninstall stops and disables the service and removes its definition. The definition
// stays while the service runs: without it nothing could stop the service any more.
func (s linuxService) uninstall(path string) error {
	stopErr := s.quietly(s.Stop())
	if errors.Is(stopErr, service.ErrNoAnswer) { // it may be running: Active couldn't say either
		return fmt.Errorf("the masir service didn't stop: %w", stopErr)
	}
	_ = s.quietly(s.Disable())
	if stopErr != nil && s.Active() {
		return fmt.Errorf("the masir service didn't stop: %w", stopErr)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Drop the fcontext rule labelServiceBinary added; best effort — semanage may be
	// absent, and the rule names a path this removal is about to empty anyway.
	_ = command.Run(context.Background(), limits.Action, exec.Command("semanage", "fcontext", "-d", service.BinaryPath()))
	return s.do(s.Reload())
}

// quietly is do without the command's own words on the terminal: they go into the error.
func (s linuxService) quietly(argv []string) error {
	if len(argv) == 0 {
		return nil
	}
	var out strings.Builder
	if err := service.Run(context.Background(), &out, &out, argv...); err != nil {
		return fmt.Errorf("%s: %w: %s", argv[0], err, lastLine(out.String()))
	}
	return nil
}

// restartCommand is what restartService runs as root.
func restartCommand() []string {
	s, err := currentLinuxService()
	if err != nil {
		return nil
	}
	return s.Restart()
}

func restartService() error {
	s, err := currentLinuxService()
	if err != nil {
		return err
	}
	if elevated() {
		return s.do(s.Restart())
	}
	return asRootDo(s.Restart()...)
}
