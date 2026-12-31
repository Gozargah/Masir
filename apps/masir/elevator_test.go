//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// tools is a machine that has these programs and no others, with their contents.
func tools(t *testing.T, programs map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range programs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

const (
	realSudo = "\x7fELF"
	shim     = "#!/bin/sh\nexec doas \"$@\"\n"
)

func TestWhichToolMasirAsks(t *testing.T) {
	stubRoot(t, false, "")
	for _, tc := range []struct {
		name     string
		programs map[string]string
		want     string
		asks     string
		command  string
		shell    string
	}{
		{"sudo", map[string]string{"sudo": realSudo}, "sudo", "sudo asks for your password", "sudo id", "sudo su -"},
		{"both", map[string]string{"sudo": realSudo, "doas": realSudo}, "sudo", "sudo asks for your password", "sudo id", "sudo su -"},
		{"doas", map[string]string{"doas": realSudo}, "doas", "doas asks for your password", "doas id", "doas su -"},
		{"a sudo that is a script for doas", map[string]string{"sudo": shim, "doas": realSudo}, "doas", "doas asks for your password", "doas id", "doas su -"},
		{"a sudo that is a script", map[string]string{"sudo": shim}, "sudo", "sudo asks for your password", "sudo id", "sudo su -"},
		{"neither", nil, "", "it needs root", "su root -c 'id'", "su -"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools(t, tc.programs)
			ask := canAskPassword
			t.Cleanup(func() { canAskPassword = ask })
			canAskPassword = func() bool { return true }
			if got := elevator(); got != tc.want {
				t.Errorf("elevator = %q, want %q", got, tc.want)
			}
			if got := []string{elevationAsk(), asRootCommand("id"), rootShell()}; !slices.Equal(got, []string{tc.asks, tc.command, tc.shell}) {
				t.Errorf("said %q", got)
			}
			help := map[string]string{"sudo": "; asks for sudo", "doas": "; asks for doas", "": "; needs root"}[tc.want]
			if tc.name == "both" {
				help = "; asks for sudo or doas"
			}
			if got := elevationHelp(); got != help {
				t.Errorf("help ends in %q, want %q", got, help)
			}
		})
	}
	// Sudo is often installed for execution only, and then nobody can see what it is.
	tools(t, map[string]string{"sudo": shim, "doas": realSudo})
	path, _ := exec.LookPath("sudo")
	if err := os.Chmod(path, 0o111); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 && elevator() != "sudo" {
		t.Error("an unreadable sudo isn't taken for sudo")
	}
}

// fakeDoas is a doas with this body, with a terminal to ask on or without.
func fakeDoas(t *testing.T, terminal bool, body string) {
	t.Helper()
	stubRoot(t, false, "")
	path := os.Getenv("PATH")
	tools(t, map[string]string{"doas": "#!/bin/sh\n" + body + "\n"})
	t.Setenv("PATH", os.Getenv("PATH")+":"+path)
	look, ask := lookPath, canAskPassword
	t.Cleanup(func() { lookPath, canAskPassword = look, ask })
	lookPath = func(name string) (string, error) {
		if name == "sudo" {
			return "", exec.ErrNotFound
		}
		return look(name)
	}
	canAskPassword = func() bool { return terminal }
}

func TestDoasRunsTheCommand(t *testing.T) {
	// It becomes the command, as doas does, after what masir asked of it.
	const become = `[ "$1" = -n ] && { shift; echo quiet; }; [ "$1" = -- ] || exit 9; shift; exec "$@"`
	for terminal, want := range map[bool]string{true: "out\nerr\n", false: "quiet\nout\nerr\n"} {
		fakeDoas(t, terminal, become)
		var err error
		out := printed(t, func() { err = asRootDo("sh", "-c", "echo out; echo err >&2") })
		if err != nil || strings.Count(out, "\n") != strings.Count(want, "\n") || !strings.Contains(out, "err\n") || strings.Contains(out, "quiet") == terminal {
			t.Errorf("terminal %v: %v\n%s", terminal, err, out)
		}
	}
	// A command that fails says so itself, also when it quotes doas later on.
	fakeDoas(t, true, become)
	var err error
	out := printed(t, func() { err = asRootDo("sh", "-c", "printf d >&2; echo 'isk full, doas: no' >&2; exit 1") })
	if !errors.Is(err, errReported) || out != "disk full, doas: no\n" {
		t.Errorf("a failing command: %v, printed %q", err, out)
	}
	out = printed(t, func() { err = asRootDo("sh", "-c", "printf do >&2; exit 1") })
	if !errors.Is(err, errReported) || out != "do" {
		t.Errorf("a failing command that says little: %v, printed %q", err, out)
	}
	// A daemon it leaves behind can keep stderr open. That mustn't keep masir waiting.
	out = printed(t, func() { err = asRootDo("sh", "-c", "sleep 5 & exit 0") })
	if err != nil {
		t.Errorf("a command that leaves a process: %v %q", err, out)
	}
	fakeDoas(t, true, "kill -INT $$")
	if printed(t, func() { err = asRootDo("true") }); !cancelled(err) {
		t.Errorf("Ctrl-C at the password: %v", err)
	}
}

// What doas says is the only way to tell its refusal from the command's failure.
func TestDoasRefusalsAreExplained(t *testing.T) {
	enable := []string{"/usr/local/bin/masir", "daemon", "enable", "--user", "1000", "--confirmed"}
	for _, tc := range []struct {
		name, says        string
		argv              []string
		headline, advises string
		cmd               string
	}{
		{"no terminal", "a tty is required", enable, "only in a terminal", "nopass", "masir daemon enable --user 1000"},
		{"no terminal, -n", "Authentication required", enable, "only in a terminal", "ssh -t", "masir daemon enable --user 1000"},
		{"OpenBSD's words", "Authorization required", []string{"systemctl", "restart", "masird"}, "only in a terminal", "nopass", "masir daemon restart"},
		{"no rule", "Operation not permitted", enable, "doesn't allow this account", "doas.conf", "masir daemon enable --user 1000"},
		{"no rule for a session", "Operation not permitted", []string{"/x/masir", "daemon", "run", "--user", "1000", "--detach", "/x/masird.log"},
			"doesn't allow this account", "install the masir service once as root:", "masir daemon enable --user " + currentUser()},
		{"a wrong password", "Authentication failed", enable, "didn't accept the password", "", ""},
		{"no configuration", "doas is not enabled, /etc/doas.conf: No such file or directory", enable, "isn't set up", "doas.conf", "masir daemon enable --user 1000"},
		{"something else", "no passwd entry for self", enable, "doas failed: no passwd entry for self", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// In pieces, as err(3) writes it.
			fakeDoas(t, false, `printf doas >&2; printf ': ' >&2; echo '`+tc.says+`' >&2; exit 1`)
			var err error
			out := printed(t, func() { err = asRootDo(tc.argv...) })
			if err == nil || errors.Is(err, errReported) || out != "" {
				t.Fatalf("err = %v, printed %q", err, out)
			}
			headline, adv := describe(err)
			if !strings.Contains(headline, tc.headline) || !strings.Contains(adv.text, tc.advises) || tc.cmd != "" && !slices.Equal(adv.cmds, []string{tc.cmd}) {
				t.Errorf("%s\n%+v", headline, adv)
			}
		})
	}
}

// doas can't put the daemon in the background as `sudo -b` does.
func TestDoasStartsTheSessionDaemonDetached(t *testing.T) {
	asked := filepath.Join(t.TempDir(), "asked")
	fakeDoas(t, true, `echo "$@" >`+asked)
	log, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if err := startElevatedDaemon("1000", true, log); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(asked)
	if !strings.HasSuffix(string(out), " daemon run --user 1000 --idle --detach "+log.Name()+"\n") || !strings.HasPrefix(string(out), "-- /") {
		t.Errorf("doas ran %q", out)
	}
	if canElevateSilently() != true { // this doas never refuses
		t.Error("a doas that doesn't ask isn't noticed")
	}
	fakeDoas(t, true, `echo 'doas: Authentication required' >&2; exit 1`)
	if canElevateSilently() {
		t.Error("a doas that asks isn't noticed")
	}
}

func TestWhoIsBehindDoas(t *testing.T) {
	for _, tc := range []struct {
		name            string
		doasUser        string
		above           string // the account of the process above
		service         string
		headline, again string // of the refusal; empty when root is the person
		uid             string
	}{
		{name: "a server's root", above: "0", uid: "0"},
		{name: "root's own doas", doasUser: "0", above: "0", uid: "0"},
		{name: "a user", doasUser: "501", above: "501", headline: "This needs your normal user", again: "Run it again without doas:", uid: "501"},
		{name: "a shell that doas opened", doasUser: "501", above: "0", headline: "This needs your normal user", again: "without doas", uid: "501"},
		{name: "a name that isn't here", doasUser: "gone", above: "0", headline: "This needs your normal user", again: "without doas"},
		{name: "a name that isn't here, from a user's shell", doasUser: "gone", above: "501", headline: "This needs your normal user", again: "without doas", uid: "501"},
		{name: "a doas that says nothing", above: "501", headline: "masir runs as root here, but user501 started it", again: "without doas or su", uid: "501"},
		{name: "a doas that says nothing, where root is served", above: "501", service: "0", headline: "The masir service on this machine serves root, not user501.", uid: "501"},
		{name: "a user where root is served", doasUser: "501", above: "501", service: "0", headline: "The masir service on this machine serves root, not user501.", uid: "501"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubMachine(t, tc.service, "")
			stubRoot(t, true, "")
			t.Setenv("DOAS_USER", tc.doasUser)
			accountAbove = func() string { return tc.above }
			tools(t, map[string]string{"sudo": realSudo, "doas": realSudo})
			if got := callingUser(); got != tc.uid {
				t.Errorf("the account behind it is %q, want %q", got, tc.uid)
			}
			err := clientRefusal("masir status")
			if rootIsPerson() != (tc.headline == "") || (err == nil) != (tc.headline == "") {
				t.Fatalf("root is the person: %v, refusal %v", rootIsPerson(), err)
			}
			if err == nil {
				return
			}
			ue, _ := asUserError(err)
			if ue == nil || !strings.HasPrefix(ue.headline, tc.headline) || !strings.Contains(ue.advice.text, tc.again) || !slices.Contains(ue.advice.cmds, "masir status") {
				t.Errorf("refusal:\n%v", err)
			}
			if tc.service == "0" && tc.doasUser != "" && !slices.Contains(ue.advice.cmds, "doas su -") {
				t.Errorf("the way to a root shell isn't doas's:\n%v", err)
			}
			if err := daemonEnable(args{}); err == nil {
				t.Error("an install without --user picked an account")
			}
		})
	}
}

// The kernel's own answer, which a stub can't stand in for.
func TestProcessOwner(t *testing.T) {
	name, real, effective, ok := processOwner(os.Getpid())
	me := currentUser()
	if !ok || name == "" || real != me || effective != me {
		t.Errorf("processOwner = %q, %q, %q, %v; want uid %s", name, real, effective, ok, me)
	}
	if _, _, _, ok := processOwner(0); ok {
		t.Error("there is no process above a container's first one")
	}
}

// doas hands root the person's PATH. What the person can write to must not be on it.
func TestRootsPathIsTrusted(t *testing.T) {
	old := rootControls
	t.Cleanup(func() { rootControls = old })
	rootControls = func(dir string) (string, bool) { return dir, !strings.HasPrefix(dir, "/home") }
	const mine = "/home/me/bin:/usr/local/bin:/usr/bin"
	for _, tc := range []struct {
		name, sudo, doas, want string
		root                   bool
	}{
		{name: "doas", doas: "501", root: true, want: "/usr/local/bin:/usr/bin:/usr/sbin:/sbin:/bin"},
		{name: "a sudo without a secure_path", sudo: "501", root: true, want: "/usr/local/bin:/usr/bin:/usr/sbin:/sbin:/bin"},
		{name: "a server's root", root: true, want: mine},
		{name: "a user", want: mine},
	} {
		stubRoot(t, tc.root, tc.sudo)
		t.Setenv("DOAS_USER", tc.doas)
		t.Setenv("PATH", mine)
		keepTrustedPath()
		if got := os.Getenv("PATH"); got != tc.want {
			t.Errorf("%s: PATH = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The person can point a symlink of theirs elsewhere while root's process still runs.
func TestRootsPathHasNoSymlinks(t *testing.T) {
	real, err := filepath.EvalSymlinks("/usr/bin")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "bin")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	stubRoot(t, true, "")
	t.Setenv("DOAS_USER", "501")
	t.Setenv("PATH", link)
	keepTrustedPath()
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if slices.Contains(dirs, link) || len(dirs) == 0 || dirs[0] != real {
		t.Errorf("PATH = %q, want %s first and not %s", dirs, real, link)
	}
}

func TestRootControls(t *testing.T) {
	if _, ok := rootControls("/usr/bin"); !ok {
		t.Error("/usr/bin isn't trusted")
	}
	for _, dir := range []string{"/tmp", "bin", "", "/no/such/dir", t.TempDir()} {
		if _, ok := rootControls(dir); ok && os.Geteuid() != 0 {
			t.Errorf("%q is trusted", dir)
		}
	}
}

// doas may ask for the password every time, so an update that needs root for the CLI's own
// copy and for the service asks once.
func TestAnUpdateAsksForRootOnce(t *testing.T) {
	stubMachine(t, "501", "")
	stubRoot(t, false, "")
	bin := filepath.Join(t.TempDir(), "service")
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	staged := t.TempDir()
	if err := os.WriteFile(filepath.Join(staged, "masir"), []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := serviceBinaryPath
	t.Cleanup(func() { serviceBinaryPath = path })
	serviceBinaryPath = func() string { return bin }

	job := &pb.UpdateJob{StagedDir: staged, Version: "9"}
	if got := updateSelfArgs(job, "/new", "/old"); !slices.Equal(got[len(got)-2:], []string{"--service-user", "501"}) {
		t.Errorf("a stale service: %q", got)
	}
	if err := os.WriteFile(bin, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := updateSelfArgs(job, "/new", "/old"); slices.Contains(got, "--service-user") {
		t.Errorf("a service that is up to date: %q", got)
	}
}

// Through PAM doas asks on stderr, before it says anything about the answer there.
func TestToolWordsAfterAPrompt(t *testing.T) {
	for name, tc := range map[string]struct {
		pieces []string
		own    bool
		shown  string
	}{
		"refused":                    {[]string{"Password:", "\n", "doas: authentication failed\n"}, true, "Password:\n"},
		"refused, in pieces":         {[]string{"Pass", "word:", "\n", "do", "as: Authentication failed\n"}, true, "Password:\n"},
		"with a name":                {[]string{"doas (a@b) password: ", "doas: Authentication failed\n"}, true, "doas (a@b) password: "},
		"the command failed":         {[]string{"Password:", "\n", "it broke\n", "doas: not me\n"}, false, "Password:\nit broke\ndoas: not me\n"},
		"the command says one word":  {[]string{"Pass"}, false, "Pass"},
		"nobody was asked, and fine": {nil, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var shown strings.Builder
			w := &toolWords{prefix: "doas: ", command: &shown}
			for _, p := range tc.pieces {
				if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
					t.Fatal(n, err)
				}
			}
			if !w.own() {
				_ = w.release()
			}
			if w.own() != tc.own || shown.String() != tc.shown {
				t.Errorf("own %v, shown %q; want %v, %q", w.own(), shown.String(), tc.own, tc.shown)
			}
		})
	}
}

// The log's path comes from the account, and root opens it.
func TestTheDetachedDaemonsLogBelongsToItsAccount(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	dir := t.TempDir()
	own, link, pipe := filepath.Join(dir, "own"), filepath.Join(dir, "link"), filepath.Join(dir, "pipe")
	if err := errors.Join(os.WriteFile(own, []byte("before\n"), 0o600), os.Symlink(own, link), syscall.Mkfifo(pipe, 0o600)); err != nil {
		t.Fatal(err)
	}
	f, err := openLogOf(me, own)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("after\n")
	f.Close()
	if raw, _ := os.ReadFile(own); string(raw) != "before\nafter\n" {
		t.Errorf("the log holds %q", raw)
	}
	for name, c := range map[string][2]string{
		"another account's": {me + "1", own}, "a link": {me, link}, "a pipe": {me, pipe},
		"a directory": {me, dir}, "none": {me, own + "x"}, "a device": {me, "/dev/null"},
	} {
		if f, err := openLogOf(c[0], c[1]); err == nil {
			f.Close()
			t.Errorf("%s was opened", name)
		}
	}
}
