package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/client"
	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-core/transport"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

var errNoService = errors.New("installing the masir daemon as a service isn't supported on this OS yet")

// noService says that nothing here can run a service, and how masir runs instead.
func noService(user string) error {
	if runtime.GOOS != "linux" {
		return errNoService
	}
	return &userError{
		headline: "There is no service manager here to install masir into: neither systemd nor OpenRC runs this system.",
		advice: advice{"In a container, or under a supervisor of your own, run the daemon in the foreground instead (as root for TUN mode):",
			[]string{"masir daemon run --user " + user}},
		cause: errNoService,
	}
}

// Machine calls replaceable in tests so they never touch the host.
var (
	serviceIsInstalled = service.Installed
	serviceIsSupported = service.Supported
	containedFn        = service.Contained
	firstProcessFn     = service.FirstProcess

	startElevatedDaemonFn = startElevatedDaemon
	privilegedWait        = func(ok func() bool, timeout time.Duration, failure string) error {
		return waitFor(ok, timeout, failure)
	}

	stopServiceForInstallFn  = stopServiceForInstall
	restartServiceFn         = restartService
	holdTrafficFn            = holdTraffic
	installBinaryFn          = installBinary
	installServiceFn         = installService
	waitServiceReadyFn       = waitServiceReady
	reconcileServiceUnitFn   = reconcileServiceUnit
	canElevateSilentlyFn     = canElevateSilently
	serviceDefinitionPathFn  = serviceDefinitionPath
	serviceAliveFn           = func() bool { return client.AliveAt(serviceSocket("")) }
	interactiveFn            = ui.Interactive
	serviceInstallDir        = service.InstallDir
	serviceBinaryPath        = service.BinaryPath
	ensureInstalledDirectory = geopack.EnsureInstalledDirectory
)

func daemonStart(a args) error {
	if serviceIsInstalled() { // the service is the supervisor; start it, not a second daemon
		if serviceAliveFn() { // starting is restarting, which would drop every connection
			return awaitRunningService()
		}
		return daemonStarter{command: "masir daemon start", privileged: true}.run(a, func() error {
			return elevatedStep(restartCommand(), "Starting the masir service", "Couldn't start the service", "The masir service is running.", restartServiceAndWait)
		})
	}
	if daemonAliveFn() {
		ui.Info("The masir daemon is already running.")
		return nil
	}
	return daemonStarter{command: "masir daemon start", privileged: elevated()}.run(a, func() error {
		return startSessionDaemon("Daemon started in the background.")
	})
}

// awaitRunningService says that the service runs once its daemon answers: one that is still
// booting has its socket open already, and may yet crash.
func awaitRunningService() error {
	s := ui.Spin("Waiting for the masir service")
	if err := serviceAnswers("", "The masir service hasn't answered yet."); err != nil {
		if cancelled(err) {
			return err
		}
		failWith(s, "", err)
		return errReported
	}
	s.Stop("The masir service is already running.")
	return nil
}

// startSessionDaemon starts a daemon that no service supervises, and says done.
func startSessionDaemon(done string) error {
	s := ui.Spin("Starting the masir daemon")
	if err := ensureDaemon(false); err != nil {
		failWith(s, "", err)
		return errReported
	}
	s.Stop(done)
	return nil
}

// restartServiceAndWait restarts the service and waits until its daemon answers. The
// service manager is done as soon as it has started the process, which may still crash.
func restartServiceAndWait() error {
	if err := restartServiceFn(); err != nil {
		return err
	}
	if elevatedResult != "" {
		return nil // the masir that asked for permission waits, and can say more than this one
	}
	return serviceAnswers("", "The masir service hasn't answered yet.")
}

// serviceAnswers waits for the service's daemon. When it stays silent the failure is
// silent, which says what was done, and where the daemon's log is.
func serviceAnswers(user, silent string) error {
	err := waitServiceReadyFn(user)
	if err == nil || cancelled(err) {
		return err
	}
	return &userError{headline: silent, advice: advice{text: "Its log is in " + daemonLogPath() + "."}, cause: err}
}

// serviceReadyTimeout covers a start that waits for the ports of the daemon it replaced.
const serviceReadyTimeout = 15 * time.Second

// waitServiceReady waits until the service's daemon answers a call. A socket that accepts
// isn't enough: the daemon opens it before it has loaded anything.
func waitServiceReady(user string) error {
	sock := serviceSocket(user)
	served := elevated() || sock == paths.PrivilegedSocketPath(os.Getuid())
	return waitFor(func() bool { return serviceAnswersAt(sock, served) }, serviceReadyTimeout, "no answer on "+sock)
}

// serviceAnswersAt reports whether the service's daemon on sock is up. It answers calls only
// from the user it serves and from root; served is whether this is one of them. For anybody
// else, who may still restart it as root, being turned away is the answer.
func serviceAnswersAt(sock string, served bool) bool {
	if served {
		return answersAt(sock)
	}
	// A daemon that is booting leaves the connection waiting. One that dies closes it, but
	// then there is nothing left to connect to: only a running daemon does it twice.
	return turnedAwayAt(sock) && turnedAwayAt(sock)
}

// turnedAwayAt reports whether the daemon on sock accepted a connection and closed it.
func turnedAwayAt(sock string) bool {
	ctx, cancel := context.WithTimeout(appCtx, 2*time.Second)
	defer cancel()
	conn, err := transport.DialContext(ctx, sock)
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()
	_, err = conn.Read(make([]byte, 1))
	return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
}

func answersAt(sock string) bool {
	conn, c, err := client.DialSocket(sock)
	if err != nil {
		return false
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(appCtx, 2*time.Second)
	defer cancel()
	_, err = c.GetStatus(ctx, &pb.GetStatusRequest{})
	return err == nil
}

// servedUser is whom the service serves: named, which is what --user says, else the uid in
// the installed definition, because the app's permission prompt records no account and
// whoever handles the service may not be the one it serves. Without either it is the
// account behind this command, which is root only when root is the person.
func servedUser(named string) string {
	return cmp.Or(named, definedUser(serviceDefinitionPathFn()), callingUser())
}

// serviceSocket is where the service answers. Its name has the uid the service serves.
func serviceSocket(user string) string {
	for _, u := range []string{user, servedUser("")} {
		if uid, err := strconv.Atoi(u); err == nil {
			return paths.PrivilegedSocketPath(uid)
		}
	}
	return paths.PrivilegedSocketPath(0) // Windows, where every daemon answers on one pipe
}

var definedUserRe = regexp.MustCompile(`--user(?:</string>\s*<string>|\s+)(\d+)`)

// definedUser is the uid that the service definition at path serves, or "".
func definedUser(path string) string {
	text, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := definedUserRe.FindSubmatch(text); m != nil {
		return string(m[1])
	}
	return ""
}

// elevatedStep runs work that may ask for a password on this terminal. A spinner would
// paint over that prompt and over what sudo or doas says about a wrong password, so there is one
// only when nothing will be asked.
//
// argv is what the work runs as root: which tool that takes is said before a spinner runs.
func elevatedStep(argv []string, doing, failed, done string, work func() error) error {
	chooseElevator(argv...)
	if canElevateSilentlyFn() {
		s := ui.Spin(doing)
		if err := work(); err != nil {
			if cancelled(err) {
				return err
			}
			failWith(s, failed, err)
			return errReported
		}
		s.Stop(done)
		return nil
	}
	ui.Info(doing + "; " + elevationAsk(argv...) + ".")
	if err := work(); err != nil {
		switch {
		case cancelled(err):
			return err
		case errors.Is(err, errReported): // sudo, or what was run, said why
			ui.Error(failed + ".")
		default:
			failWith(plainFailer{}, failed, err)
		}
		return errReported
	}
	ui.Success(done)
	return nil
}

// plainFailer lets failWith report a failure that had no spinner.
type plainFailer struct{}

func (plainFailer) Fail(msg string) { ui.Error(msg) }

func daemonStop(args) error {
	c, ok := runningDaemon()
	if !ok {
		ui.Info("The masir daemon isn't running.")
		return nil
	}
	ctx, cancel := rpc()
	defer cancel()
	if _, err := c.Shutdown(ctx, &pb.ShutdownRequest{}); err != nil {
		return err
	}
	ui.Success("Daemon stopped. Proxy and TUN are off until it starts again.")
	return nil
}

func daemonRestart(a args) error {
	if serviceIsInstalled() {
		return daemonStarter{command: "masir daemon restart", privileged: true}.run(a, func() error {
			return elevatedStep(restartCommand(), "Restarting the masir service", "Couldn't restart the service", "Service restarted.", restartServiceAndWait)
		})
	}
	// Without a service this starts a session daemon, as a client command does, so the
	// same accounts are turned away (see rootRefusal).
	if err := rootRestartRefusal(); err != nil {
		return err
	}
	if err := otherUserRefusal("masir daemon restart"); err != nil {
		return err
	}
	if firstProcessFn() && daemonAliveFn() {
		return advised("The daemon is what this container runs, so stopping it ends the container.", "Restart the container instead:", "docker restart <container>")
	}
	return daemonStarter{command: "masir daemon restart", privileged: elevated()}.run(a, restartSessionDaemon)
}

func restartSessionDaemon() error {
	done := "Daemon started in the background."
	if c, ok := runningDaemon(); ok {
		done = "Daemon restarted."
		ctx, cancel := rpc()
		_, err := c.Shutdown(ctx, &pb.ShutdownRequest{})
		cancel()
		if err != nil {
			return err
		}
		if err := waitFor(func() bool { return !daemonAlive() }, 10*time.Second, "the daemon didn't stop"); err != nil {
			return err
		}
	}
	return startSessionDaemon(done)
}

func daemonEnable(a args) error {
	user := a.str("user")
	if user == "" {
		if behindUser() { // the service would serve root, not the account behind sudo or doas
			return refuseClient("masir daemon enable")
		}
		user = currentUser()
	}
	if err := cantEnable(user); err != nil { // before anybody reads about a trial
		return err
	}
	return daemonStarter{command: "masir daemon enable", user: user, privileged: true, installs: true}.run(a, func() error {
		return enableService(user, a.boolean("confirmed", false) || a.boolean("yes", false))
	})
}

// daemonLabel relabels the system service's copy of masir for SELinux and restarts
// the service so the new domain applies: the one-command repair when an update or a
// system relabel left the binary with a label that starts the daemon confined
// (docs/selinux.md).
func daemonLabel(args) error {
	if !serviceIsInstalled() {
		return fail("no service is installed, so there is no service binary to relabel")
	}
	if !elevated() {
		return elevate("daemon", "label")
	}
	if err := service.EnsureBinaryLabel(serviceBinaryPath()); err != nil {
		return err
	}
	if err := restartServiceFn(); err != nil {
		return err
	}
	if err := serviceAnswers("", "The service binary is labeled for SELinux, but the service hasn't answered yet."); err != nil {
		return err
	}
	ui.Success("The service binary is labeled for SELinux and the service restarted.")
	return nil
}

// daemonRollback restores the service's previous binary after an update that installed
// but didn't start. `masir update` keeps it beside the service's copy.
func daemonRollback(args) error {
	if !serviceIsInstalled() {
		return fail("no service is installed, so there is no previous service version to restore")
	}
	if !elevated() {
		return elevate("daemon", "rollback")
	}
	bin := serviceBinaryPath()
	prev := bin + ".previous"
	if _, err := os.Stat(prev); err != nil {
		return fail("there is no previous version to restore")
	}
	if err := rollbackHeld(bin, labelServiceBinary); err != nil {
		return err
	}
	if err := serviceAnswers("", "The previous masir version is back in place, but the service hasn't answered yet."); err != nil {
		return err
	}
	ui.Success("The previous masir version is running.")
	return nil
}

// rollbackHeld is rollbackServiceBinary for the installed service, with traffic held.
func rollbackHeld(bin string, label func(string) error) error {
	release, restarted := func() {}, false
	stop := func() (bool, error) {
		release = holdTrafficFn("")
		return stopServiceForInstallFn()
	}
	restart := func() error {
		err := restartServiceFn()
		restarted = err == nil
		return err
	}
	err := rollbackServiceBinary(bin, stop, restart, label)
	if err != nil && !restarted { // or the hold waits for the tunnel of the version that is back
		release()
	}
	return err
}

// stageRollbackFile copies from to dst+".rollback" and verifies the copy, leaving dst
// untouched until the service is stopped and every file has been staged.
func stageRollbackFile(from, dst string, mode os.FileMode) error {
	tmp := dst + ".rollback"
	os.Remove(tmp)
	if err := copyFile(from, tmp, mode); err != nil {
		return err
	}
	same, err := sameContent(from, tmp)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if !same {
		os.Remove(tmp)
		return fmt.Errorf("the saved rollback copy of %s doesn't match %s", filepath.Base(from), filepath.Base(dst))
	}
	return nil
}

type rollbackStage struct {
	dst    string
	remove bool // remove dst instead of replacing it
}

// rollbackRename swaps rollback files; replaceable in tests to simulate rename failure.
var rollbackRename = os.Rename

// applyRollbackStages swaps every staged file into place after all copies were
// verified. It keeps a backup of each existing file and restores the previous
// state if any rename fails, so the geo pair is never left mixed.
func applyRollbackStages(staged []rollbackStage) error {
	type appliedStage struct {
		dst       string
		bak       string
		hadBak    bool
		newPlaced bool
	}
	var applied []appliedStage
	restore := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			a := applied[i]
			if a.newPlaced {
				_ = os.Remove(a.dst)
			}
			if a.hadBak {
				_ = rollbackRename(a.bak, a.dst)
			}
		}
	}
	for _, s := range staged {
		bak := s.dst + ".rollback-old"
		os.Remove(bak)
		_, statErr := os.Lstat(s.dst)
		hadBak := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			restore()
			return statErr
		}
		if hadBak {
			if err := rollbackRename(s.dst, bak); err != nil {
				restore()
				return err
			}
			if s.remove {
				applied = append(applied, appliedStage{dst: s.dst, bak: bak, hadBak: true})
				continue
			}
			if err := rollbackRename(s.dst+".rollback", s.dst); err != nil {
				_ = rollbackRename(bak, s.dst)
				restore()
				return err
			}
			applied = append(applied, appliedStage{dst: s.dst, bak: bak, hadBak: true, newPlaced: true})
			continue
		}
		if s.remove {
			continue
		}
		if err := rollbackRename(s.dst+".rollback", s.dst); err != nil {
			restore()
			return err
		}
		applied = append(applied, appliedStage{dst: s.dst, newPlaced: true})
	}
	for _, a := range applied {
		if a.hadBak {
			_ = os.Remove(a.bak)
		}
	}
	return nil
}

// rollbackServiceBinary restores the service binary and, when saved, its geo pair.
// On Windows the running service is stopped first; on failure after stopping it is
// started again so a failed rollback doesn't also leave the service down.
func rollbackServiceBinary(bin string, stop func() (bool, error), restart func() error, label func(string) error) error {
	assets := filepath.Dir(bin)
	prev := bin + ".previous"
	if _, err := os.Stat(prev); err != nil {
		return fail("there is no previous version to restore")
	}
	var staged []rollbackStage
	cleanup := func() {
		for _, s := range staged {
			if !s.remove {
				os.Remove(s.dst + ".rollback")
			}
		}
	}
	add := func(from, dst string, mode os.FileMode) error {
		if err := stageRollbackFile(from, dst, mode); err != nil {
			return err
		}
		staged = append(staged, rollbackStage{dst: dst})
		return nil
	}
	stageErr := func() error {
		if err := add(prev, bin, 0o755); err != nil {
			return err
		}
		// Combined updates save the active geo pair beside the service binary. Older
		// binary-only updates have no pair to restore.
		ip := filepath.Join(assets, "geoip.dat")
		site := filepath.Join(assets, "geosite.dat")
		if _, err := os.Stat(ip + ".previous"); err == nil {
			if _, err := os.Stat(site + ".previous"); err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if err := add(ip+".previous", ip, 0o644); err != nil {
				return err
			}
			if err := add(site+".previous", site, 0o644); err != nil {
				return err
			}
			meta := filepath.Join(assets, geopack.InstalledName)
			if _, err := os.Stat(meta + ".previous"); err == nil {
				if err := add(meta+".previous", meta, 0o600); err != nil {
					return err
				}
			} else if os.IsNotExist(err) {
				staged = append(staged, rollbackStage{dst: meta, remove: true})
			} else {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	}()
	if stageErr != nil {
		cleanup()
		return stageErr
	}
	stopped, err := stop()
	if err != nil {
		cleanup()
		return fmt.Errorf("couldn't stop the masir service to roll back: %w", err)
	}
	failed := func(err error) error {
		if stopped {
			if rerr := restart(); rerr != nil {
				return fmt.Errorf("%w (and the masir service didn't restart: %v)", err, message(rerr))
			}
		}
		return err
	}
	if err := applyRollbackStages(staged); err != nil {
		cleanup()
		return failed(err)
	}
	applyFileIcon(bin, assets)
	if err := label(bin); err != nil {
		return failed(err)
	}
	if err := restart(); err != nil {
		return err
	}
	return nil
}

// daemonDisable removes the service in the order that leaves nothing holding the ports.
//
// The service's daemon has to stop before anything else: a supervisor's own stop
// (launchd's bootout, systemd's disable --now, the SCM's Delete) answers as soon as the
// job is gone, while the daemon it stopped still holds the proxy port and the TUN. The
// app starts the bundled daemon the moment this returns, so a return that didn't wait for
// the ports is what showed "proxy: listen tcp 0.0.0.0:7890: bind: address already in
// use" on a machine whose only proxy was the one being removed.
//
// --user names the user the service serves, so root finds that user's settings; --ports
// waits for the ports those settings ask for.
func daemonDisable(a args) error {
	if !serviceIsInstalled() {
		ui.Info("No masir service is installed; nothing to remove.")
		return nil
	}
	user := servedUser(a.str("user"))
	if !elevated() {
		// The elevated copy is a new process: forward the options the caller chose, or a
		// `--ports=false` here would still wait for ports there.
		argv := []string{"daemon", "disable", "--user", user}
		if !a.boolean("ports", true) {
			argv = append(argv, "--ports=false")
		}
		if a.boolean("stopped", false) {
			argv = append(argv, "--stopped")
		}
		return elevate(argv...)
	}
	waitPorts := a.boolean("ports", true)
	// Stop it over the socket while it still answers: the reply waits for Xray's TUN and
	// proxy to be down, which is the half a supervisor's stop never waits for.
	if !a.boolean("stopped", false) {
		stopBeforeRemove(user)
	}
	if err := removeServiceFn(); err != nil {
		return err
	}
	if err := removeInstallDir(); err != nil {
		return err
	}
	if waitPorts {
		if err := waitPortsFree(user, removePortTimeout); err != nil {
			cliDiagnostic("Release service ports", err)
			detail := "A required port is still in use."
			if match := portRe.FindStringSubmatch(err.Error()); match != nil {
				detail = "Port " + match[1] + " is still in use."
			}
			return &userError{
				headline: "The masir service is removed, but the ports it used are still taken, so the next daemon would start without the proxy.",
				details:  detail,
				advice:   advice{text: "Quit whatever still holds the port, then start masir again:", cmds: []string{"masir connect"}},
			}
		}
	}
	ui.Success("The masir service is removed. The daemon runs in the background again when masir needs it.")
	return nil
}

// The machine calls removing the service makes, replaceable in tests so they never touch
// the machine they run on.
var (
	waitPortsFree    = masird.WaitPortsFree
	removeServiceFn  = uninstallService
	removeInstallDir = func() error {
		_ = os.RemoveAll(masird.HoldDir()) // one file that a hold may still have loaded
		return os.RemoveAll(service.InstallDir())
	}
)

// removePortTimeout bounds the wait for the removed service's ports. Xray closes its
// listeners in BeginShutdown, before it answers; the rest is the time a process needs to
// be reaped, and past this the failure is worth reporting rather than hiding.
const removePortTimeout = 15 * time.Second

// stopBeforeRemove asks the service's daemon to exit and waits for its socket. It runs as
// root, so it must name the socket by the uid the service serves, which is seldom root's
// own (see servedUser). Nothing answering is not a failure — a service that
// was already stopped has nothing left to stop.
func stopBeforeRemove(user string) {
	uid, err := strconv.Atoi(user)
	if err != nil {
		return // not a uid: this OS names its sockets another way
	}
	if err := stopTheDaemon(paths.PrivilegedSocketPath(uid)); err != nil {
		ui.Note("The service's daemon didn't answer the stop; removing the service anyway.", ui.Yellow("▲ Service"))
	}
}

// daemonCheck answers a running daemon that is about to install this version: stdin
// holds the user's rules and where the geo data is, stdout gets the rules this version
// can't build. It changes nothing.
//
// The daemon runs it with pipes. Typed at a terminal it would wait on stdin for ever, which
// looks like a hang, so it says what it is instead.
func daemonCheck(args) error {
	if ui.Interactive() {
		return advised("This is an internal command: the daemon runs it on a new version before installing it.",
			"To check your own rules, run:", "masir rules check")
	}
	return masird.CheckRules(os.Stdin, os.Stdout)
}

// daemonRun runs the daemon in this process, in the foreground: it's how the background
// daemon and the root service run (both start this same executable).
//
// --detach starts it in the background instead, which doas can't do for the masir that runs it,
// as sudo can. It names the log, because this process's own output may not be what that masir
// gave doas: where doas asks for a password through PAM, as on FreeBSD, the command's stdout
// is its stderr.
func daemonRun(a args) error {
	if path := a.str("detach"); path != "" {
		exe, err := self()
		if err != nil {
			return err
		}
		log, err := openLogOf(a.str("user"), path)
		if err != nil {
			return err
		}
		defer log.Close()
		argv := []string{exe, "daemon", "run"}
		if user := a.str("user"); user != "" {
			argv = append(argv, "--user", user)
		}
		if a.boolean("idle", false) {
			argv = append(argv, "--idle")
		}
		return startDetached(argv, log)
	}
	return runDaemon(masird.Options{User: a.str("user"), Idle: a.boolean("idle", false), Version: version})
}

// startDetached starts argv in the background, in a session of its own, writing to log.
func startDetached(argv []string, log *os.File) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// ensureDaemon starts the daemon in the background, as this user, unless something
// already answers (a background daemon or the root service). An idle daemon keeps Xray
// down until masir is turned on: commands that only need the daemon for subscriptions,
// rules or updates don't start proxying. `masir daemon start` starts it normally,
// following the saved settings.
//
// An installed service is the supervisor, never a second daemon beside it: the app asks
// the service manager for those, and the CLI must not undo that by spawning its own.
func ensureDaemon(idle bool) error {
	if serviceIsInstalled() {
		// The service is the supervisor. Starting anything here would race it for the
		// socket, and a takeover stops its daemon cleanly — which the service manager
		// does not restart (Restart=on-failure treats a clean exit as intended).
		if daemonAlive() {
			return nil
		}
		return advised("The masir service is installed but isn't running.", "Start it with:", "masir daemon start")
	}
	bin, err := self()
	if err != nil {
		return err
	}
	return client.Start(appCtx, bin, idle)
}

// cantEnable is why no service can be installed for user, or nil.
func cantEnable(user string) error {
	if !serviceIsSupported() { // before whom masir serves: nothing here can run a service
		return noService(user)
	}
	return enableRefusal(user)
}

// enableService installs the daemon as a privileged service serving user (a uid, or a
// SID on Windows). Run as the user, it re-runs itself with privileges: sudo or doas asks
// for the password, or Windows for permission.
func enableService(user string, confirmed bool) error {
	if user == "" {
		user = installUser()
	}
	if err := cantEnable(user); err != nil {
		return err
	}
	src, err := self()
	if err != nil {
		return err
	}
	if !elevated() {
		if err := preflightGeoForInstall(src); err != nil {
			return err
		}
		// Ask and stop here, as the person: as root the daemon is found by the uid it
		// serves, not by this process's own sockets.
		approved, err := stopBeforeInstall(user, confirmed)
		if err != nil {
			return err
		}
		argv := []string{"daemon", "enable", "--user", user, "--watched"}
		if confirmed || approved {
			argv = append(argv, "--confirmed")
		}
		return elevate(argv...)
	}
	if err := preflightGeoForInstall(src); err != nil {
		return err
	}
	if _, err := stopBeforeInstall(user, confirmed); err != nil {
		return err
	}
	if _, err := installBinaryFn(src); err != nil {
		return err
	}
	if err := installServiceFn(serviceBinaryPath(), user); err != nil {
		return err
	}
	if err := serviceAnswers(user, "masir is installed as a system service, but the service hasn't answered yet."); err != nil {
		return err
	}
	if rootIsPerson() && user == "0" { // nobody was going to ask root
		ui.Success("masir is installed as a system service. It starts at boot.")
		return nil
	}
	ui.Success("masir is installed as a system service. It starts at boot, and TUN mode needs no permission prompt from now on.")
	return nil
}

// preflightInstallGeo validates geo data before stopping any running daemon so a
// missing or incomplete geo pair cannot leave the user's daemon stopped.
func preflightInstallGeo(src string) error {
	dir := service.InstallDir()
	managedGeo, err := geopack.Managed(dir)
	if err != nil {
		if !elevated() && errors.Is(err, os.ErrPermission) {
			// The elevated invocation will re-run this check with root rights before
			// stopping any daemon.
			return nil
		}
		return err
	}
	assets := filepath.Dir(src)
	if geopack.Packed(assets) {
		stage, err := os.MkdirTemp("", "masir-geo-preflight-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		if err := geopack.Expand(assets, stage); err != nil {
			return err
		}
		assets = stage
	}
	_, err = preflightServiceGeo(assets, dir, managedGeo)
	return err
}

// stopBeforeInstall asks before taking down the daemon that would hold the install up,
// then stops it over the socket. The service manager's own stop (launchd's bootout,
// systemd's stop) sends a signal, and that waits on the streams a client keeps open —
// the app holds two — so asking over the socket stops it at once.
//
// It reports whether a running daemon was actually stopped (so the caller knows whether
// stop consent was given), distinguishing that from the no-daemon case.
//
// There is a prompt only in a terminal: the app's Install Service is the person's answer
// already, and its pkexec'd masir has no terminal to ask on. The elevated CLI
// inherits the original confirmation only when consent was given, and still prompts or
// stops a daemon that restarted while masir was asking for permission.
func stopBeforeInstall(user string, confirmed bool) (bool, error) {
	sock, ok := socketForInstall(user)
	if !ok {
		return false, nil
	}
	if !confirmed {
		stop, err := confirmInstallStop("A masir daemon is already running. Stop it and install the service?", true)
		if err != nil {
			return false, err
		}
		if !stop {
			return false, advised("Nothing was installed: a running daemon owns the socket, and the service can't take it over while it does.",
				"Install it when you're ready:", "masir daemon enable")
		}
	}
	s := ui.Spin("Stopping the masir daemon")
	if err := stopTheDaemon(sock); err != nil {
		failWith(s, "Couldn't stop the daemon. ", err)
		return false, errReported
	}
	s.Stop("Daemon stopped.")
	return true, nil
}

// socketForInstall is where the daemon the install must stop answers. As the person that
// is the live socket; as root it is the service's socket for the uid it serves, which is
// why the lookup takes the uid rather than trusting root's own.
func socketForInstall(user string) (string, bool) {
	if sock, ok := liveDaemonSocket(); ok {
		return sock, true
	}
	if !elevated() {
		return "", false
	}
	uid, err := strconv.Atoi(user)
	if err != nil {
		return "", false
	}
	sock := paths.PrivilegedSocketPath(uid)
	return sock, client.AliveAt(sock)
}

// stopDaemonAt asks the daemon on sock to exit and waits until it has let go of it.
func stopDaemonAt(sock string) error {
	conn, c, err := client.DialSocket(sock)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(appCtx, 5*time.Second)
	defer cancel()
	// A daemon that exits before answering is stopped too; the socket is what counts.
	_, _ = c.Shutdown(ctx, &pb.ShutdownRequest{})
	return waitFor(func() bool { return !client.AliveAt(sock) }, 10*time.Second, "the daemon didn't stop")
}

// liveDaemonSocket, stopTheDaemon, and preflightGeoForInstall are the machine calls
// an install makes. Tests replace them so they never touch the host machine.
var (
	confirmInstallStop     = ui.Confirm
	liveDaemonSocket       = client.LiveSocket
	stopTheDaemon          = stopDaemonAt
	preflightGeoForInstall = preflightInstallGeo
	installUser            = currentUser
)

// enableTun turns TUN on, elevating the daemon first when it isn't root.
func enableTun() error {
	if err := ensurePrivileged(tunNeedsPrivilege); err != nil {
		return err
	}
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetTunEnabledResponse, error) {
		return c.SetTunEnabled(ctx, &pb.SetTunEnabledRequest{Enabled: true})
	})
	return err
}

// tunNeedsPrivilege is why TUN asks for a password.
const tunNeedsPrivilege = "TUN mode routes all system traffic, which needs " + privilegeName + "."

// ensurePrivileged makes sure a privileged daemon is answering, and says why. If the
// one running isn't, it starts the daemon as root (Administrator on Windows) for this
// session, which takes over from the background daemon. It installs nothing: `masir
// daemon enable` is the user's choice, offered once it worked.
func ensurePrivileged(why string) error { return ensurePrivilegedFor(why, false) }

// ensurePrivilegedFor is ensurePrivileged; with trial, the daemon it starts doesn't bring up
// a tunnel that is saved as on, which would come before the trial of it.
func ensurePrivilegedFor(why string, trial bool) error {
	st, err := currentStatus()
	if err != nil {
		return err
	}
	if st.Privileged {
		return nil
	}
	if firstProcessFn() { // a daemon that took over from it would end the container
		return &userError{headline: why, advice: containerRootAdvice}
	}
	dir, err := paths.ConfigDir()
	if err != nil {
		return err
	}
	logPath := filepath.Join(dir, "masird.log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// It goes on as the daemon it replaces: one that was started for this command, with
	// masir off, mustn't come back with whatever was on when masir last ran. A daemon that is
	// on and couldn't start Xray is not off.
	off := !st.GetSettings().GetPower() && !st.XrayRunning || trial && st.GetSettings().GetTun()
	note := elevationNote(currentUser(), off) // first, as it finds out which tool allows this
	if !canElevateSilently() {                // only warn when a prompt is actually coming
		ui.Note(why+"\n"+note, ui.Yellow("▲ Elevated Privileges Required"))
	}
	err = startElevatedDaemonFn(currentUser(), off, logf)
	logf.Close()
	if err != nil {
		return err
	}

	resetCachedClient() // the privileged daemon takes over the socket
	s := ui.Spin("Starting the daemon with " + privilegeName)
	err = privilegedWait(func() bool {
		c, ok := runningDaemon()
		if !ok {
			return false
		}
		ctx, cancel := context.WithTimeout(appCtx, time.Second)
		defer cancel()
		res, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
		return err == nil && res.Status.Privileged
	}, 30*time.Second, "")
	if err != nil && !errors.Is(err, context.Canceled) && appCtx.Err() == nil {
		// A daemon answering somewhere else is the more useful fact than the log path:
		// it is a start this command didn't wait for, or a takeover it should know about.
		failure := "the privileged daemon didn't start; see " + logPath
		if live, ok := liveDaemonSocket(); ok {
			failure = "the privileged daemon didn't start; a daemon answers on " + live
		}
		err = errors.New(failure)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || ui.IsCancel(err) {
			return err
		}
		if appCtx.Err() != nil {
			return appCtx.Err()
		}
		s.Fail(err.Error())
		return errReported
	}
	s.Stop("The daemon runs with " + privilegeName + ".")
	if serviceIsSupported() && !serviceIsInstalled() && !rootIsPerson() {
		ui.Info(enableTip)
	}
	return nil
}

// ensureRootDir is paths.EnsureRootDir, replaceable in tests so install paths are
// checked without needing root or touching the machine.
var ensureRootDir = paths.EnsureRootDir

// ensureInstallRoots protects the install path components before installation: /Library
// and its helper directory on macOS, /usr/local/lib on Linux and FreeBSD, and the service
// directory.
func ensureInstallRoots(goos, dir string) error {
	var roots []string
	switch goos {
	case "darwin":
		roots = []string{"/Library", path.Dir(dir), dir}
	case "linux", "freebsd":
		roots = []string{path.Dir(dir), dir}
	default:
		return nil
	}
	for _, root := range roots {
		if err := ensureRootDir(root, 0, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// restartServiceAfterFailure starts a service that stopServiceForInstall stopped
// before a failed replacement, so a failed install doesn't also leave it down.
func restartServiceAfterFailure(stopped bool, cause error) error {
	if !stopped {
		return cause
	}
	if err := restartServiceFn(); err != nil {
		return fmt.Errorf("%w (and the masir service didn't restart: %v)", cause, message(err))
	}
	return cause
}

// installBinary copies this executable and the geo data beside it into service.InstallDir(),
// which only root or Administrators can change: the service must never run a binary
// the user can modify. (On Windows the service writes the Wintun driver it embeds.)
func installBinary(src string) (string, error) {
	dir := serviceInstallDir()
	if err := ensureInstallRoots(runtime.GOOS, dir); err != nil {
		return "", err
	}
	if err := ensureInstalledDirectory(dir); err != nil {
		return "", err
	}
	managedGeo, err := geopack.Managed(dir)
	if err != nil {
		return "", err
	}
	assets := filepath.Dir(src)
	if geopack.Packed(assets) {
		stage, err := geopack.NewStaging(dir)
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(stage)
		if err := geopack.Expand(assets, stage); err != nil {
			return "", err
		}
		assets = stage
	}
	copyGeo, err := preflightServiceGeo(assets, dir, managedGeo)
	if err != nil {
		return "", err
	}
	stopped, err := stopServiceForInstallFn()
	if err != nil {
		return "", fmt.Errorf("couldn't stop the masir service before replacing its binary: %w", err)
	}
	fail := func(err error) (string, error) {
		return "", restartServiceAfterFailure(stopped, err)
	}
	name := filepath.Base(serviceBinaryPath())
	bin := filepath.Join(dir, name)
	// The service runs this copy as root. A short write or a swapped source must not
	// become the daemon.
	if ok, err := copyFileVerified(src, bin, 0o755); err != nil {
		return fail(err)
	} else if !ok {
		return fail(errors.New("the service's copy of masir doesn't match the running binary"))
	}
	os.Remove(filepath.Join(dir, "masird")) // the separate daemon binary of earlier versions
	if runtime.GOOS == "darwin" {
		// An older app wrapper is not part of the service now, and a stale wrapper
		// would keep the wrong name and icon in Login Items. Do not try to remove a
		// lowercase "masir": on the default case-insensitive APFS it is this same file.
		os.RemoveAll(filepath.Join(dir, "Masir.app"))
	}
	for _, f := range []string{"geoip.dat", "geosite.dat"} {
		if !copyGeo {
			break
		}
		from := filepath.Join(assets, f)
		to := filepath.Join(dir, f)
		if ok, err := copyFileVerified(from, to, 0o644); err != nil {
			return fail(err)
		} else if !ok {
			return fail(errors.New("the service's copy of " + f + " doesn't match the running data"))
		}
	}
	if managedGeo {
		_, ipErr := os.Stat(filepath.Join(dir, "geoip.dat"))
		_, siteErr := os.Stat(filepath.Join(dir, "geosite.dat"))
		if ipErr == nil && siteErr == nil {
			if err := geopack.Record(dir); err != nil {
				return fail(err)
			}
		}
	}
	// Give the service binary the app's Finder icon, so Login Items shows Masir's icon
	// instead of the generic executable. The files sit beside it; updates re-apply them.
	for _, f := range []string{"AppIcon.rsrc", "FinderInfo.bin"} {
		to := filepath.Join(dir, f)
		for _, from := range []string{
			filepath.Join(filepath.Dir(src), "..", f),
			filepath.Join(filepath.Dir(src), f),
			to,
		} {
			if filepath.Clean(from) == filepath.Clean(to) {
				break
			}
			if fi, err := os.Stat(from); err == nil && !fi.IsDir() {
				if err := copyFile(from, to, 0o644); err != nil {
					return fail(err)
				}
				break
			}
		}
	}
	applyFileIcon(bin, dir)
	if err := labelServiceBinary(bin); err != nil {
		return fail(err)
	}
	return bin, nil
}

func copyFile(from, to string, mode os.FileMode) error {
	_, err := copyFileSum(from, to, mode, false)
	return err
}

func copyFileVerified(from, to string, mode os.FileMode) (bool, error) {
	want, err := copyFileSum(from, to, mode, true)
	if err != nil {
		return false, err
	}
	got, err := hashFile(to)
	if err != nil {
		return false, err
	}
	return got == want, nil
}

func copyFileSum(from, to string, mode os.FileMode, digest bool) ([32]byte, error) {
	var zero [32]byte
	in, err := os.Open(from)
	if err != nil {
		return zero, err
	}
	defer in.Close()
	tmp := to + ".new"
	os.Remove(tmp)
	out, err := geopack.CreateInstalledFile(tmp, mode)
	if err != nil {
		return zero, err
	}
	var src io.Reader = in
	var h io.Writer
	if digest {
		s := sha256.New()
		h = s
		src = io.TeeReader(in, s)
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		os.Remove(tmp)
		return zero, err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return zero, err
	}
	preserveOwner(tmp, to)
	if err := os.Rename(tmp, to); err != nil { // replacing in place keeps a running copy intact
		os.Remove(tmp)
		return zero, err
	}
	if digest {
		copy(zero[:], h.(interface{ Sum([]byte) []byte }).Sum(nil))
	}
	return zero, nil
}

// asRoot re-runs this binary as root with args (see asRootDo), attached to the terminal for
// the prompt.
func asRoot(args ...string) error {
	if _, err := os.Executable(); err != nil {
		return err
	}
	return asRootDo(thisMasir(args)...)
}

// thisMasir is the command that runs this binary with args.
func thisMasir(args []string) []string {
	exe, _ := os.Executable()
	return append([]string{exe}, args...)
}

// sudoFailure is why sudo itself didn't start to run argv.
func sudoFailure(err error, argv ...string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return noElevator(argv)
	}
	return fmt.Errorf("run sudo: %w", err)
}

// asRootByHand is the masir command root can run in place of argv, or "" when there
// is none: the update helpers take files that are gone once masir has failed.
func asRootByHand(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	switch filepath.Base(argv[0]) {
	case "systemctl", "rc-service", "launchctl", "service":
		return "masir daemon restart"
	}
	if len(argv) < 3 || argv[1] != "daemon" {
		return ""
	}
	switch argv[2] {
	case "enable", "disable", "rollback", "label", "sync-unit", "cleanup":
		return "masir " + strings.Join(slices.DeleteFunc(slices.Clone(argv[1:]), func(a string) bool {
			return a == "--confirmed" || a == "--watched" // masir's own notes to itself
		}), " ")
	}
	return ""
}

// asRootCommand is cmd as the person types it to run it as root.
func asRootCommand(cmd string) string {
	if elevated() {
		return cmd
	}
	if tool := elevator(); tool != "" {
		return tool + " " + cmd
	}
	return "su root -c " + quoteArg(cmd)
}

// asRootDo runs argv as root through sudo or doas, attached to the terminal for the password
// prompt. A process that is root already runs argv itself: a server whose only account is root
// often has neither. When the command fails, it has already said why (as have sudo and
// launchctl), so the error reports nothing more. When sudo refuses the account or argv, doas
// runs it instead if it is installed.
func asRootDo(argv ...string) error {
	if elevated() {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return errReported
			}
			return fmt.Errorf("run %s: %w", argv[0], err)
		}
		return nil
	}
	if chooseElevator(argv...) == "doas" {
		return runDoas(argv, os.Stdout)
	}
	return runSudo(argv)
}

// runSudo runs argv as root through sudo, or doas when sudo refuses. On a terminal sudo's words
// go straight there. Without one they wait for the end, with those of the command: sudo may
// print a lecture, which can be any text, before it says that it can't ask.
func runSudo(argv []string) error {
	terminal := canAskPassword()
	var said bytes.Buffer
	cmd := sudoCommand(argv)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if !terminal {
		cmd.Stderr = &said
	} else if _, doas := rootTools(); doas {
		cmd.Stderr = io.MultiWriter(os.Stderr, &said)
	}
	cmd.WaitDelay = time.Second // what the command leaves running may keep its stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if failure := sudoAsksInVain(sudosLastLines(said.String()), argv); failure != nil {
			return failure
		}
	}
	if !terminal {
		_, _ = os.Stderr.Write(said.Bytes())
	}
	switch {
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return nil
	case sudoRefused(err, said.String()):
		chooseElevator()
		return runDoas(argv, os.Stdout)
	case exit != nil:
		return errReported
	}
	return sudoFailure(err, argv...)
}

// daemonUnit prints the service definition this binary would install for the uid, so an
// updater can compare it with the installed one without writing anything.
func daemonUnit(a args) error {
	uid, err := strconv.Atoi(servedUser(a.str("user")))
	if err != nil {
		return fail("--user names the uid the service serves")
	}
	bin, err := self()
	if err != nil {
		return err
	}
	fmt.Print(serviceDefinition(bin, uid))
	return nil
}

// daemonSyncUnit rewrites the installed service definition from the service's own binary
// and reloads the service manager, which restarts the service when the file changed so
// the new sandbox applies now. It runs as root.
func daemonSyncUnit(a args) error {
	user := servedUser(a.str("user"))
	retry := a.boolean("retry", false)
	if !elevated() {
		flags := []string{"daemon", "sync-unit", "--user", user}
		if retry {
			flags = append(flags, "--retry")
		}
		return elevate(flags...)
	}
	return applySyncedServiceUnit(user, retry)
}

// syncServiceUnit is sync-unit with root rights. It does nothing when the installed
// definition already matches what the service's binary carries.
func syncServiceUnit(user string) error {
	return applySyncedServiceUnit(user, false)
}

func applySyncedServiceUnit(user string, retry bool) error {
	return syncServiceUnitWith(user, func(path, text string) error {
		return applyHeld(path, text, user, retry, func() error {
			return applyServiceDefinition(path, text, retry)
		})
	})
}

// applyHeld runs apply, which makes text the definition at path, and holds traffic unless
// that leaves the service alone: when nothing changes and it isn't a retry.
func applyHeld(path, text, user string, retry bool, apply func() error) error {
	if old, err := os.ReadFile(path); err == nil && string(old) == text && !retry {
		return apply()
	}
	return whileHeld(user, apply)
}

// whileHeld holds traffic for a restart of the service, and lets it go if that fails and
// the service isn't back as it was either.
func whileHeld(user string, restart func() error) error {
	release := holdTrafficFn(user)
	err := restart()
	if err != nil && !errors.As(err, new(serviceBackError)) {
		release()
	}
	return err
}

// serviceBackError is why a change to the service failed, when the service runs again as
// it did before. Its tunnel may still be on the way.
type serviceBackError struct{ error }

func (e serviceBackError) Unwrap() error { return e.error }

// daemonHold keeps traffic from leaving around the tunnel until the daemon that runs now
// has been replaced by one with a tunnel, or until its limit. See holdTraffic.
func daemonHold(a args) error {
	return masird.RunHold(appCtx, serviceSocket(a.str("user")), os.Stdout)
}

var startHold = masird.HoldTraffic // replaceable in tests

// holdTraffic starts that in the background, for work with root rights that is about to
// restart the service for an update. Call the result if the service didn't start again.
// The tunnel is the installed service's, so its definition says whom to ask about it, before
// whoever runs the update: root can serve itself on a machine that a user's app updates.
func holdTraffic(user string) (release func()) {
	exe, err := self()
	if err != nil {
		return func() {}
	}
	return startHold(exe, cmp.Or(definedUser(serviceDefinitionPathFn()), user))
}

func syncServiceUnitWith(user string, apply func(string, string) error) error {
	path := serviceDefinitionPath()
	if path == "" {
		return nil // this OS keeps no definition file
	}
	if !serviceIsInstalled() {
		return fail("no masir service is installed")
	}
	// Reconciling never changes whom the service serves, whoever runs the update.
	uid, err := strconv.Atoi(cmp.Or(definedUser(path), user))
	if err != nil {
		return fail("--user names the uid the service serves")
	}
	// The definition comes from the service's own binary: after an update the masir in
	// hand may still be the old version while the service already runs the new one.
	bin := serviceBinaryPath()
	if _, err := os.Stat(bin); err != nil {
		if bin, err = self(); err != nil {
			return err
		}
	}
	out, err := definitionFrom(bin, strconv.Itoa(uid))
	if err != nil {
		return fmt.Errorf("read the service definition from %s: %w", bin, err)
	}
	if len(out) == 0 {
		return nil
	}
	if err := apply(path, string(out)); err != nil {
		return err
	}
	ui.Success("The masir service definition is up to date.")
	return nil
}

// reconcileServiceUnit updates the installed definition when the service's binary would
// write a different one, asking for root only when it has to. A release that changes the
// unit (capabilities, sandbox) must apply it, not leave it for the next reinstall.
func reconcileServiceUnit() error {
	user := servedUser("")
	if stale, err := serviceUnitIsStale(user); err != nil || !stale {
		return err
	}
	if !elevated() {
		// The service's own binary, not this one: after an update the CLI in hand may be
		// the copy that couldn't replace itself.
		exe, args := service.BinaryPath(), []string{"daemon", "sync-unit", "--user", user}
		ui.Note("The new masir carries a different service definition; applying it so the sandbox and capabilities take effect ("+
			elevationAsk(append([]string{exe}, args...)...)+").", ui.Yellow("▲ Updating the service definition"))
		return asRootExe(exe, args...)
	}
	return syncServiceUnit(user)
}

// serviceUnitIsStale reports whether the service's binary would write another definition than
// the installed one. The error says the binary didn't answer, so nobody knows.
func serviceUnitIsStale(user string) (bool, error) {
	path := serviceDefinitionPathFn()
	if path == "" || !serviceIsInstalled() {
		return false, nil
	}
	bin := serviceBinaryPath()
	if _, err := os.Stat(bin); err != nil {
		return false, nil // no service binary yet; `daemon enable` writes the definition
	}
	out, err := definitionFrom(bin, user)
	if errors.Is(err, command.ErrNoAnswer) || errors.Is(err, context.Canceled) {
		return false, fmt.Errorf("read the service definition from %s: %w", bin, err)
	}
	if err != nil || len(out) == 0 {
		return false, nil // an older service binary without `unit`; the next enable fixes it
	}
	cur, err := os.ReadFile(path)
	return err != nil || string(cur) != string(out), nil
}

// unitLimit bounds asking a masir binary for the definition it carries. Tests shorten it.
var unitLimit = limits.Local

// definitionFrom is the service definition that the masir at bin would write for user.
func definitionFrom(bin, user string) ([]byte, error) {
	return command.Output(appCtx, unitLimit, exec.Command(bin, "daemon", "unit", "--user", user))
}

// self is this executable, resolved through symlinks: masir is also the daemon, so the
// background daemon and the service run this same file.
func self() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func waitFor(ok func() bool, timeout time.Duration, failure string) error {
	return client.WaitFor(appCtx, ok, timeout, failure)
}

// run runs one command of the service manager, as root; see service.Run.
func run(name string, args ...string) error {
	if err := service.Run(context.Background(), os.Stdout, os.Stderr, append([]string{name}, args...)...); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
