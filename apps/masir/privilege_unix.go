//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

// privilegeName is what TUN needs, in the words of this OS.
const privilegeName = "root"

// elevationNote explains, before it happens, how masir gets privileges.
func elevationNote(user string, idle bool) string {
	argv, _ := sessionDaemon(user, idle)
	return "masir starts its daemon as root for this session; " + elevationAsk(argv...) + "."
}

// privilegeOwner is who may change the service's files.
const privilegeOwner = "root"

// elevationAsk finishes "To do X, ..." with how masir gets the rights, to run argv if that is
// known.
func elevationAsk(argv ...string) string {
	tool := elevator(argv...)
	switch {
	case tool == "":
		return "it needs root"
	case !canAskPassword(): // it may still allow it: by a rule, or with a dialog of its own
		return tool + " has to allow it"
	}
	return tool + " asks for your password"
}

// elevationHelp ends a command's help with how it gets the rights. Every command builds the
// help, so it doesn't ask sudo whether it allows this account.
func elevationHelp() string {
	switch sudo, doas := rootTools(); {
	case elevated():
		return ""
	case sudo && doas:
		return "; asks for sudo or doas"
	case sudo:
		return "; asks for sudo"
	case doas:
		return "; asks for doas"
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
		if uid != unknownAccount {
			from.UID = uid
		}
		if from.Tool == "" {
			from.Tool = unknownTool
		}
	}
	return from
}

// unknownTool is the Elevation.Tool of a command whose tool left no trace.
const unknownTool = "?"

// unknownAccount is the account above when the system didn't say, which is not that there is
// none: masir then takes the command neither for root's own nor for anybody's.
const unknownAccount = "?"

// How long ps may take, and whether it once gave no answer.
var (
	psLimit  = limits.Local
	psSilent atomic.Bool
)

// accountAbove is the uid of the account whose process started this one, "" when there is none
// to find, or unknownAccount. Tests replace it.
var accountAbove = func() string {
	name, real, effective, ok := processOwner(os.Getppid())
	switch {
	case !ok && psSilent.Load():
		return unknownAccount
	case !ok:
		return ""
	case name == "doas": // one that waits for its command still knows who ran it
		return real
	}
	return effective // not the real one: `su` waits as root on the account's behalf
}

// keepTrustedPath leaves out of root's PATH what an ordinary account can write to. doas passes
// the person's on, and so does a sudo without a secure_path, as Alpine's and macOS's are: a
// planted systemctl or nft there would run as root, and the directories of root's tools, such
// as that of ip, can be missing.
func keepTrustedPath() {
	if !behindUser() {
		return
	}
	var dirs []string
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), "/usr/sbin", "/usr/bin", "/sbin", "/bin") {
		// Never the name of a symlink: its owner could point it elsewhere later.
		if real, ok := rootControls(dir); ok && !slices.Contains(dirs, real) {
			dirs = append(dirs, real)
		}
	}
	_ = os.Setenv("PATH", strings.Join(dirs, string(filepath.ListSeparator)))
}

// rootControls returns the directory that dir is once symlinks are followed, and whether only
// root can change what that holds, or put another in its place. It says nothing about dir itself.
var rootControls = func(dir string) (real string, ok bool) {
	if !filepath.IsAbs(dir) {
		return "", false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	dir = real
	for leaf := true; ; leaf, dir = false, filepath.Dir(dir) {
		fi, err := os.Stat(dir)
		if err != nil {
			return "", false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		// In a sticky directory above it, others can add names but not replace this one.
		shared := fi.Mode().Perm()&0o022 != 0 && (leaf || fi.Mode()&os.ModeSticky == 0)
		if !ok || st.Uid != 0 || shared {
			return "", false
		}
		if dir == filepath.Dir(dir) {
			return real, true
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
	if tool == unknownTool && callingUser() == "" {
		return &userError{
			headline: "masir runs as root here, and the system didn't say who started it.",
			advice:   advice{"For your own masir, run it without doas or su:", []string{asPerson(path)}},
			note:     "For root's own masir, run it in a root login shell.",
		}
	}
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
	if tool == "" || (tool == "sudo" && sudoAnswer.slow) {
		return false
	}
	// No answer counts as "it will ask": then nothing paints over a prompt.
	_, err := answerWithin(silentElevationLimit, exec.Command(tool, "-n", "true"))
	if errors.Is(err, errElevatorIsSlow) && tool == "sudo" {
		sudoAnswer.slow = true
	}
	return err == nil
}

// silentElevationLimit bounds that question. Tests shorten it.
var silentElevationLimit = limits.Local

// sessionDaemon is the command that startElevatedDaemon runs as root.
func sessionDaemon(user string, idle bool) ([]string, error) {
	exe, err := self()
	argv := []string{exe, "daemon", "run", "--user", user}
	if idle {
		argv = append(argv, "--idle")
	}
	return argv, err
}

// writtenSince is what the file holds after the first offset bytes, up to 64 KB of it:
// sudo's lecture can be a file of any length.
func writtenSince(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.NewSectionReader(f, offset, 64<<10))
	return string(b)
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
	argv, err := sessionDaemon(user, idle)
	if err != nil {
		return err
	}
	if elevated() {
		return startDetached(argv, log)
	}
	if chooseElevator(argv...) == "doas" {
		return runDoas(append(argv, "--detach", log.Name()), os.Stdout)
	}
	cmd := sudoCommand(argv, "-b")
	cmd.Stdin = os.Stdin // the password prompt itself goes to the terminal
	cmd.Stdout, cmd.Stderr = log, log
	before, _ := log.Seek(0, io.SeekEnd)
	if err := cmd.Run(); err != nil {
		// Read from the log: the daemon keeps what it was given as stderr, so that can't be a pipe.
		said := writtenSince(log.Name(), before)
		if sudoRefused(err, said) {
			chooseElevator()
			return runDoas(append(argv, "--detach", log.Name()), os.Stdout)
		}
		if failure := sudoAsksInVain(said, argv); failure != nil {
			return failure
		}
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
