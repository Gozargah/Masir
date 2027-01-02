package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const privilegeName = "Administrator rights"

func elevationNote(string, bool) string {
	return "masir starts its daemon as Administrator for this session; Windows asks for permission."
}

const privilegeOwner = "Administrators"

func elevationAsk(...string) string { return "Windows asks for permission" }

// elevationHelp ends a command's help with how it gets the rights.
func elevationHelp() string {
	if elevated() {
		return ""
	}
	return "; asks for permission"
}

const enableTip = "Tip: `masir daemon enable` installs the daemon as a Windows service that starts at boot, so connecting won't ask for permission again."

// elevated is a variable so tests can be an Administrator without being one.
var elevated = func() bool { return windows.GetCurrentProcessToken().IsElevated() }

// rootRefusal allows every command as Administrator: UAC elevation keeps the same
// account, so an elevated masir serves the same user and reaches the daemon it starts,
// and the daemon answers on one machine-wide pipe. Unix's split between root's sockets
// and SUDO_UID's has no equivalent here.
func rootRefusal(string) error { return nil }

// rootIsPerson and behindUser tell Unix's two kinds of root apart; Windows has neither.
func rootIsPerson() bool { return false }

func behindUser() bool { return false }

func refuseClient(string) error { return nil }

// keepTrustedPath is for Unix, where doas hands root the PATH of the person.
func keepTrustedPath() {}

// otherUserRefusal and enableRefusal are Unix guards: every daemon here answers on one
// pipe, which turns other accounts away itself.
func otherUserRefusal(string) error { return nil }

func enableRefusal(string) error { return nil }

// rootRestartRefusal is the Unix guard; Windows has nothing to guard against.
func rootRestartRefusal() error { return nil }

// canElevateSilently reports whether becoming Administrator won't prompt: only when
// this process already is one.
func canElevateSilently() bool { return elevated() }

// startElevatedDaemon starts `masir daemon run` as Administrator in the background,
// serving user, until it's stopped or Windows restarts. Windows asks for permission
// unless this process is already elevated.
func startElevatedDaemon(user string, idle bool, log *os.File) error {
	exe, err := self()
	if err != nil {
		return err
	}
	argv := []string{"daemon", "run", "--user", user}
	if idle {
		argv = append(argv, "--idle")
	}
	if elevated() {
		return startDetached(append([]string{exe}, argv...), log)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	for i, a := range argv {
		argv[i] = windows.EscapeArg(a)
	}
	params, _ := windows.UTF16PtrFromString(strings.Join(argv, " "))
	if err := windows.ShellExecute(0, verb, file, params, nil, windows.SW_HIDE); err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return coded(exitAuthorizationCancelled, fail("Administrator permission was declined"))
		}
		return fmt.Errorf("run as Administrator: %w", err)
	}
	return nil
}

// elevate re-runs masir with args as Administrator: Windows shows its permission prompt,
// which has no limit. The elevated process writes its outcome to a file (see
// --elevated-result), and this waits for the process and then reads it.
var elevate = func(args ...string) error {
	exe, err := self()
	if err != nil {
		return err
	}
	result := filepath.Join(os.TempDir(), fmt.Sprintf("masir-elevated-%d.txt", os.Getpid()))
	os.Remove(result)
	defer os.Remove(result)

	limit := elevatedLimit
	if slices.Contains(args, "import-desktop") {
		limit = importLimit
	}
	args = append(args, "--elevated-result", result)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = windows.EscapeArg(a)
	}
	process, err := runElevated(exe, strings.Join(quoted, " "))
	if err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return coded(exitAuthorizationCancelled, fail("Administrator permission was declined"))
		}
		return fmt.Errorf("run as Administrator: %w", err)
	}
	if process != 0 {
		defer windows.CloseHandle(process)
	}
	return awaitElevated(appCtx, limit, result, func(wait time.Duration) (bool, error) {
		if process == 0 { // Windows named no process: the file is all there is to go by
			time.Sleep(wait)
			_, err := os.Stat(result)
			return err == nil, nil
		}
		event, err := windows.WaitForSingleObject(process, uint32(wait.Milliseconds()))
		if err != nil {
			return false, fmt.Errorf("wait for the administrator helper: %w", err)
		}
		return event == windows.WAIT_OBJECT_0, nil
	})
}

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	size          uint32
	mask          uint32
	window        windows.Handle
	verb          *uint16
	file          *uint16
	parameters    *uint16
	directory     *uint16
	show          int32
	instance      windows.Handle
	idList        uintptr
	class         *uint16
	classKey      windows.Handle
	hotKey        uint32
	iconOrMonitor windows.Handle
	process       windows.Handle
}

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// runElevated is ShellExecute with the "runas" verb that also hands back the process it
// started, for the caller to close. It returns once the permission prompt is answered.
func runElevated(file, parameters string) (windows.Handle, error) {
	const (
		keepProcess = 0x40  // SEE_MASK_NOCLOSEPROCESS
		noAsync     = 0x100 // SEE_MASK_NOASYNC: this thread has no message loop
	)
	verb, _ := windows.UTF16PtrFromString("runas")
	path, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return 0, err
	}
	params, err := windows.UTF16PtrFromString(parameters)
	if err != nil {
		return 0, err
	}
	info := shellExecuteInfo{mask: keepProcess | noAsync, verb: verb, file: path, parameters: params, show: windows.SW_HIDE}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, err := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		return 0, err
	}
	return info.process, nil
}

// currentUser is who the service should serve: this account's SID.
func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Uid
	}
	return ""
}

// callingUser is currentUser on Windows: UAC elevation keeps the same account, so the
// caller's own SID is already the served one (see identity.Resolve).
func callingUser() string { return currentUser() }

// asRootExe is unused on Windows: there is no service definition file to rewrite. It
// exists so the shared update code compiles.
func asRootExe(string, ...string) error {
	return errors.New("the service definition is not a file on Windows")
}
