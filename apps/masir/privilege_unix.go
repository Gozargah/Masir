//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// privilegeName is what TUN needs, in the words of this OS.
const privilegeName = "root"

// elevationNote explains, before it happens, how masir gets privileges.
func elevationNote() string {
	return "masir starts its daemon as root for this session; " + elevationAsk() + "."
}

// privilegeOwner is who may change the service's files.
const privilegeOwner = "root"

// elevationAsk finishes "To do X, ..." with how masir gets the rights.
func elevationAsk() string {
	if tool := elevator(); tool != "" {
		return tool + " asks for your password"
	}
	return "it needs root"
}

// elevationHelp ends a command's help with how it gets the rights.
func elevationHelp() string {
	switch tool := elevator(); {
	case elevated():
		return ""
	case tool != "":
		return "; asks for " + tool
	}
	return "; needs root"
}

// enableTip says how to stop being asked, once a session daemon runs as root.
const enableTip = "Tip: `masir daemon enable` starts the daemon as root at boot, so connecting won't ask for your password again."

// elevated is a variable so tests can be root without being root.
var elevated = func() bool { return os.Geteuid() == 0 }

// rootIsPerson reports whether root is the person using masir, as on a server whose only
// account is root. Root through sudo or doas isn't: there is an account behind it.
func rootIsPerson() bool { return elevated() && !behindUser() }

// behindUser reports whether this is a regular account's command that sudo or doas made root.
func behindUser() bool { return elevated() && elevatedFrom().Regular() }

// elevatedFrom is the account behind this root process, and the tool it used. doas can be
// built not to say, and `doas masir` must not pass for root's own session then: root has
// other settings and another socket. The process above tells: doas becomes the command it
// runs, so that is the person's own shell. Then the tool stays unknown, as `su -c masir` can
// look the same. A shell that doas opened without a trace looks like root's own, as one that
// `su -` opened does, and is taken for it.
func elevatedFrom() paths.Elevation {
	from := paths.ElevatedFrom()
	if from.UID != "" { // also when it is root's own
		return from
	}
	if uid := accountAbove(); uid != "" && uid != "0" {
		from.UID = uid
		if from.Tool == "" {
			from.Tool = unknownTool
		}
	}
	return from
}

// unknownTool is the Elevation.Tool of a command whose tool left no trace.
const unknownTool = "?"

// accountAbove is the uid of the account whose process started this one, or "". Tests replace it.
var accountAbove = func() string {
	name, real, effective, ok := processOwner(os.Getppid())
	switch {
	case !ok:
		return ""
	case name == "doas": // one that waits for its command still knows who ran it
		return real
	}
	return effective // not the real one: `su` waits as root on the account's behalf
}

// keepTrustedPath leaves out of root's PATH what an ordinary account can write to. sudo gives
// its command a PATH of its own; doas passes the person's on, where a planted systemctl or nft
// would run as root and where the directories of root's tools can be missing.
func keepTrustedPath() {
	if !behindUser() || elevatedFrom().Tool == "sudo" {
		return
	}
	var dirs []string
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), "/usr/sbin", "/usr/bin", "/sbin", "/bin") {
		if !slices.Contains(dirs, dir) && rootControls(dir) {
			dirs = append(dirs, dir)
		}
	}
	_ = os.Setenv("PATH", strings.Join(dirs, string(filepath.ListSeparator)))
}

// rootControls reports whether only root can change what dir holds, or put another in its place.
var rootControls = func(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for leaf := true; ; leaf, dir = false, filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		if err != nil {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		// In a sticky directory above it, others can add names but not replace this one.
		shared := fi.Mode().Perm()&0o022 != 0 && (leaf || fi.Mode()&os.ModeSticky == 0)
		if !ok || st.Uid != 0 || shared {
			return false
		}
		if dir == filepath.Dir(dir) {
			return true
		}
	}
}

// rootRefusal explains why masir won't act as a client for `sudo masir ...`. Such a client
// is root, with root's config directory and socket, while the person is the account behind
// sudo, whose daemon answers somewhere else. Root that is the person (rootIsPerson) is an
// ordinary client: the daemon it starts serves root, on the socket root looks at.
func rootRefusal(path string) error {
	if !behindUser() || mayRunAsRoot(path) {
		return nil
	}
	return refuseClient(path)
}

// refuseClient is the failure for a root client, with the command to run instead. Without
// sudo it wouldn't work either where masir serves root, so there it says that.
func refuseClient(path string) error {
	if me := callingUser(); me != "" && otherOwner(me) == "0" {
		return refuseOtherUser("0", me, path)
	}
	tool := elevatedFrom().Tool
	if tool == unknownTool {
		return &userError{
			headline: fmt.Sprintf("masir runs as root here, but %s started it, so it can't tell whose masir you mean.", accountLabel(callingUser())),
			advice:   advice{"For that account's, run it again without doas or su:", []string{asPerson(path)}},
			note:     "For root's own masir, run it in a root login shell.",
		}
	}
	return advised("This needs your normal user, not root: masir asks for permission itself.",
		"Run it again without "+tool+":", asPerson(path))
}

// rootRestartRefusal refuses `sudo masir daemon restart` when no service is installed:
// with nothing supervising it, that command starts a session root daemon this client
// can't reach. With a service, daemonRestart never asks.
func rootRestartRefusal() error {
	if !behindUser() {
		return nil
	}
	return refuseClient("masir daemon restart")
}

// canElevateSilently reports whether becoming root won't prompt: already root, or sudo
// still remembers the password (or is set up not to ask). A doas that is allowed to run only
// some commands may say no here and still not ask for those.
func canElevateSilently() bool {
	if elevated() {
		return true
	}
	tool := elevator()
	return tool != "" && exec.Command(tool, "-n", "true").Run() == nil
}

// startElevatedDaemon starts `masir daemon run` as root in the background, serving
// user, its output going to log. It isn't a service: it lasts until it's stopped or
// the machine restarts.
//
// sudo runs on this terminal, so it asks for the password here if it needs to and
// accepts one it remembers: sudo remembers per terminal, so a detached sudo would
// always find none. Its -b flag then starts the daemon in the background and returns.
// doas has no such flag, so there the root copy of masir does that itself.
func startElevatedDaemon(user string, idle bool, log *os.File) error {
	exe, err := self()
	if err != nil {
		return err
	}
	argv := []string{exe, "daemon", "run", "--user", user}
	if idle {
		argv = append(argv, "--idle")
	}
	if elevated() {
		return startDetached(argv, log)
	}
	if elevator() == "doas" {
		return runDoas(append(argv, "--detach", log.Name()), os.Stdout)
	}
	cmd := exec.Command("sudo", append([]string{"-b", "--"}, argv...)...)
	cmd.Stdin = os.Stdin // the password prompt itself goes to the terminal
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		// sudo running and exiting non-zero means the prompt was cancelled or the
		// password was wrong; sudo missing or unable to start is a broken setup.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fail("root permission wasn't granted")
		}
		return sudoFailure(err)
	}
	return nil
}

// elevate re-runs masir with args as root, through sudo or doas when it isn't root already. It is a
// variable so a test can see what the elevated copy is asked to do without becoming root.
var elevate = func(args ...string) error { return asRoot(args...) }

// currentUser is who the service should serve: this user's uid.
func currentUser() string {
	if elevated() {
		return "0"
	}
	return strconv.Itoa(os.Getuid())
}

// callingUser is the account the person uses: the one behind sudo or doas, or this process's
// own. It is "" when there is one that can't be told. A permission prompt that is neither
// (the app's osascript, pkexec) records nothing, so its caller names the uid with --user.
func callingUser() string {
	if behindUser() {
		return elevatedFrom().UID
	}
	return currentUser()
}

// stopServiceForInstall is a no-op: on Unix, a running binary can be renamed over.
func stopServiceForInstall() (bool, error) { return false, nil }

// asRootExe runs exe with args as root (see asRootDo), attached to the terminal for the
// password prompt. It is for a binary other than this one: after an update the CLI in hand may not be the
// copy that should write the service definition.
func asRootExe(exe string, args ...string) error {
	return asRootDo(append([]string{exe}, args...)...)
}
