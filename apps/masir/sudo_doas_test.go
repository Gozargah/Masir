//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// What sudo says, by what it was asked: "account" for `-v`, "list" for `-l`, "run" otherwise.
type fakeSudo struct{ account, list, run string }

const (
	needsPassword = `echo 'sudo: a password is required' >&2; exit 1`
	becomeCommand = `while [ "$1" != -- ]; do shift; done; shift; exec "$@"`
)

// bothTools is a machine with sudo and doas, and returns what each was called with so far.
func bothTools(t *testing.T, terminal bool, sudo fakeSudo, doas string) func() []string {
	t.Helper()
	stubRoot(t, false, "")
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	for name, body := range map[string]string{
		"sudo": `case " $* " in *" -v "*) ` + sudo.account + `;; *" -l "*) ` + sudo.list + `;; esac; ` + sudo.run,
		"doas": doas,
	} {
		text := "#!/bin/sh\necho \"" + name + " $*\" >>" + calls + "\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	script, ask, limit := isScript, canAskPassword, askSudoLimit
	t.Cleanup(func() { isScript, canAskPassword, askSudoLimit = script, ask, limit })
	askSudoLimit = time.Minute // a busy machine is no slow sudo
	isScript = func(string) bool { return false }
	canAskPassword = func() bool { return terminal }
	return func() []string {
		b, _ := os.ReadFile(calls)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
}

// ran is the calls that weren't just questions.
func ran(calls []string) []string {
	return slices.DeleteFunc(slices.Clone(calls), func(c string) bool {
		return strings.HasPrefix(c, "sudo -n -v") || strings.HasPrefix(c, "sudo -n -l")
	})
}

func TestDoasFollowsARefusalBySudo(t *testing.T) {
	const unlisted = `echo 'Sorry, user u may not run sudo on h.' >&2; exit 1`
	for _, tc := range []struct {
		name  string
		sudo  fakeSudo
		says  string
		first []string // the calls of the first command that aren't questions
	}{
		{"an account without rules", fakeSudo{account: unlisted}, refusedAccount, []string{"doas -- true 1"}},
		{"the same in sudo-rs", fakeSudo{account: `echo "sudo: I'm sorry u. I'm afraid I can't do that" >&2; exit 1`}, refusedAccount, []string{"doas -- true 1"}},
		{"a command that isn't listed", fakeSudo{account: "exit 0", list: "exit 1"}, refusedCommand, []string{"doas -- true 1"}},
		{"a command, after the password", fakeSudo{needsPassword, needsPassword, `echo "Sorry, user u is not allowed to execute '/bin/true 1' as root on h." >&2; exit 1`},
			refusedCommand, []string{"sudo -- true 1", "doas -- true 1"}},
		{"a command in sudo-rs", fakeSudo{needsPassword, needsPassword, `echo "sudo: I'm sorry u. I'm afraid I can't do that" >&2; exit 1`},
			refusedCommand, []string{"sudo -- true 1", "doas -- true 1"}},
		{"an account, after the password", fakeSudo{needsPassword, needsPassword, `echo 'u is not in the sudoers file.' >&2; exit 1`},
			refusedAccount, []string{"sudo -- true 1", "doas -- true 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := bothTools(t, true, tc.sudo, becomeCommand)
			var err error
			out := printed(t, func() { err = asRootDo("true", "1") })
			if err != nil || strings.Count(out, tc.says+", so masir uses doas.") != 1 {
				t.Errorf("%v, printed:\n%s", err, out)
			}
			if got := ran(calls()); !slices.Equal(got, tc.first) {
				t.Errorf("ran %q, want %q", got, tc.first)
			}
			// The rest of the command goes to doas, without a word or a question to sudo.
			before := len(calls())
			out = printed(t, func() { err = asRootDo("true", "2") })
			if got := calls()[before:]; err != nil || out != "" || !slices.Equal(got, []string{"doas -- true 2"}) {
				t.Errorf("the second time: %v, called %q, printed %q", err, got, out)
			}
			if got := []string{elevationAsk(), asRootCommand("id"), rootShell()}; !slices.Equal(got, []string{"doas asks for your password", "doas id", "doas su -"}) {
				t.Errorf("then said %q", got)
			}
		})
	}
}

func TestOnlyARefusalMakesMasirLeaveSudo(t *testing.T) {
	for name, tc := range map[string]struct {
		run    string
		failed bool
	}{
		"allowed":               {becomeCommand, false},
		"a wrong password":      {`echo 'sudo: 3 incorrect password attempts' >&2; exit 1`, true},
		"one in sudo-rs":        {`echo 'sudo: maximum 3 incorrect authentication attempts' >&2; exit 1`, true},
		"no terminal":           {`echo 'sudo: a terminal is required to read the password; either use the -S option' >&2; exit 1`, true},
		"no terminal, sudo-rs":  {`echo 'sudo: A terminal is required to authenticate' >&2; exit 1`, true},
		"no password with -n":   {needsPassword, true},
		"Ctrl-C":                {`exit 1`, true},
		"a command that failed": {`echo 'masir: not allowed' >&2; exit 1`, true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := bothTools(t, true, fakeSudo{needsPassword, needsPassword, tc.run}, becomeCommand)
			var err error
			out := printed(t, func() { err = asRootDo("true") })
			if errors.Is(err, errReported) != tc.failed || !tc.failed && err != nil {
				t.Errorf("err = %v", err)
			}
			if got := ran(calls()); !slices.Equal(got, []string{"sudo -- true"}) || strings.Contains(out, "doas") {
				t.Errorf("ran %q, printed %q", got, out)
			}
			if elevator() != "sudo" {
				t.Error("masir left sudo")
			}
		})
	}
}

func TestBothToolsRefuse(t *testing.T) {
	enable := []string{"/usr/local/bin/masir", "daemon", "enable", "--user", "1000"}
	for says, want := range map[string]string{
		"Operation not permitted": "Neither sudo nor doas allows this account to run masir as root.",
		"doas is not enabled, /etc/doas.conf: No such file or directory": refusedAccount + ", and doas isn't set up on this system.",
	} {
		calls := bothTools(t, true, fakeSudo{account: `echo 'Sorry, user u may not run sudo on h.' >&2; exit 1`}, `echo 'doas: `+says+`' >&2; exit 1`)
		var err error
		printed(t, func() { err = asRootDo(enable...) })
		headline, adv := describe(err)
		if headline != want || !slices.Equal(adv.cmds, []string{"masir daemon enable --user 1000"}) {
			t.Errorf("%s: %s\n%+v", says, headline, adv)
		}
		if got := calls(); len(got) != 2 {
			t.Errorf("%s: called %q", says, got)
		}
	}
}

func TestNeitherToolAsksWithoutATerminal(t *testing.T) {
	calls := bothTools(t, false, fakeSudo{needsPassword, needsPassword, `echo 'u is not in the sudoers file.' >&2; exit 1`}, `echo 'doas: Authentication required' >&2; exit 1`)
	var err error
	printed(t, func() { err = asRootDo("true") })
	if headline, _ := describe(err); !strings.Contains(headline, "only in a terminal") {
		t.Errorf("err = %v", err)
	}
	if got := ran(calls()); !slices.Equal(got, []string{"sudo -n -- true", "doas -n -- true"}) {
		t.Errorf("ran %q", got)
	}
}

func withoutDoas(t *testing.T) {
	look := lookPath
	t.Cleanup(func() { lookPath = look })
	lookPath = func(name string) (string, error) {
		if name == "doas" {
			return "", os.ErrNotExist
		}
		return look(name)
	}
}

// lecture is what the port's sudo on FreeBSD prints first for an account that has never given it
// a password, also when it then can't ask for one.
const lecture = `
We trust you have received the usual lecture from the local System
Administrator. It usually boils down to these three things:

    #1) Respect the privacy of others.
    #2) Think before you type.
    #3) With great power comes great responsibility.

For security reasons, the password you type will not be visible.

`

// Without a terminal, masir says what to do when sudo needs the password.
func TestSudoWithoutATerminalIsExplained(t *testing.T) {
	const wants = "This needs root, and sudo can ask for your password only in a terminal."
	enable := []string{"/usr/local/bin/masir", "daemon", "enable", "--user", "1000", "--confirmed"}
	for name, tc := range map[string]struct{ says, headline, printed string }{
		"classic":        {"sudo: a terminal is required to read the password; either use the -S option\nsudo: a password is required", wants, ""},
		"classic, -n":    {"sudo: a password is required", wants, ""},
		"sudo 1.8.21":    {"sudo: no tty present and no askpass program specified", wants, ""},
		"sudo-rs":        {"sudo: A terminal is required to authenticate", wants, ""},
		"sudo-rs, -n":    {"sudo: interactive authentication is required", wants, ""},
		"with DNS down":  {"sudo: unable to resolve host h: Name or service not known\nsudo: a password is required", wants, ""},
		"with a lecture": {lecture + "sudo: a terminal is required to read the password; either use the -S option\nsudo: a password is required", wants, ""},
		"with a lecture of the administrator's own": {"Mind the gap.\nsudo: unable to resolve host h\nsudo: a password is required", wants, ""},
		"with a long lecture":                       {strings.Repeat("Mind the gap. ", 1000) + "\nsudo: a password is required", wants, ""},
		// Anything else is shown as it is.
		"other words":         {"sudo: account validation failure", "", "sudo: account validation failure\n"},
		"the command's own":   {"sudo: a password is required\nmasir: it failed", "", "sudo: a password is required\nmasir: it failed\n"},
		"after a lecture":     {lecture + "masir: it failed", "", lecture + "masir: it failed\n"},
		"a quote of sudo's":   {"masir: it failed: sudo: a password is required", "", "masir: it failed: sudo: a password is required\n"},
		"after a warning":     {"sudo: unable to resolve host h\nit failed", "", "sudo: unable to resolve host h\nit failed\n"},
		"in another language": {"sudo: ein Passwort ist notwendig", "", "sudo: ein Passwort ist notwendig\n"},
	} {
		for _, doas := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, doas %v", name, doas), func(t *testing.T) {
				calls := bothTools(t, false, fakeSudo{needsPassword, needsPassword, "echo '" + tc.says + "' >&2; exit 1"}, becomeCommand)
				flags := "-n -- "
				if !doas {
					withoutDoas(t)
					flags = "-- "
				}
				var err error
				out := printed(t, func() { err = asRootDo(enable...) })
				if out != tc.printed || !slices.Equal(ran(calls()), []string{"sudo " + flags + strings.Join(enable, " ")}) {
					t.Errorf("printed %q, ran %q", out, ran(calls()))
				}
				if tc.headline == "" {
					if !errors.Is(err, errReported) {
						t.Errorf("%v", err)
					}
					return
				}
				headline, adv := describe(err)
				if headline != tc.headline || !strings.Contains(adv.text, "`ssh -t`") || !strings.Contains(adv.text, "`NOPASSWD`") ||
					!slices.Equal(adv.cmds, []string{"masir daemon enable --user 1000"}) {
					t.Errorf("%s\n%+v", headline, adv)
				}

				path := filepath.Join(t.TempDir(), "log")
				log, _ := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				err = startElevatedDaemon("1000", false, log)
				log.Close()
				if headline, adv := describe(err); headline != wants || !slices.Equal(adv.cmds, []string{"masir daemon enable --user " + currentUser()}) {
					t.Errorf("the session's daemon: %s\n%+v", headline, adv)
				}
			})
		}
	}
	// The session's log can have lines of another daemon after sudo's.
	bothTools(t, false, fakeSudo{run: "echo '" + lecture + "sudo: a password is required\n12:00:00 stopped' >&2; exit 1"}, "")
	log, _ := os.Create(filepath.Join(t.TempDir(), "log"))
	defer log.Close()
	if headline, _ := describe(startElevatedDaemon("1000", false, log)); headline != wants {
		t.Errorf("a shared log: %s", headline)
	}
	// A warning of sudo's that doesn't stop it is still shown.
	bothTools(t, false, fakeSudo{run: `echo 'sudo: unable to resolve host h' >&2; ` + becomeCommand}, "")
	withoutDoas(t)
	var err error
	if out := printed(t, func() { err = asRootDo("true") }); err != nil || out != "sudo: unable to resolve host h\n" {
		t.Errorf("a warning: %v, printed %q", err, out)
	}
}

// Where there is no doas, sudo on a terminal is run as it always was.
func TestSudoAloneIsLeftAlone(t *testing.T) {
	calls := bothTools(t, true, fakeSudo{run: `echo "$LC_MESSAGES"; echo 'u is not in the sudoers file.' >&2; exit 1`}, "")
	t.Setenv("LC_MESSAGES", "xx")
	withoutDoas(t)
	var err error
	out := printed(t, func() { err = asRootDo("true") })
	if !errors.Is(err, errReported) || out != "xx\nu is not in the sudoers file.\n" || !slices.Equal(calls(), []string{"sudo -- true"}) {
		t.Errorf("%v, printed %q, called %q", err, out, calls())
	}
}

func TestTheSessionDaemonFollowsARefusalToo(t *testing.T) {
	for name, tc := range map[string]struct {
		sudo fakeSudo
		runs []string // how each call starts
	}{
		"known before":       {fakeSudo{account: "exit 0", list: "exit 1"}, []string{"doas -- "}},
		"after the password": {fakeSudo{needsPassword, needsPassword, `echo 'u is not in the sudoers file.' >&2; exit 1`}, []string{"sudo -b -- ", "doas -- "}},
		"sudo allows it":     {fakeSudo{needsPassword, needsPassword, "exit 0"}, []string{"sudo -b -- "}},
	} {
		t.Run(name, func(t *testing.T) {
			calls := bothTools(t, true, tc.sudo, "exit 0")
			path := filepath.Join(t.TempDir(), "log")
			// A refusal of an earlier day is not an answer.
			if err := os.WriteFile(path, []byte("u is not in the sudoers file.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			log, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			printed(t, func() { err = startElevatedDaemon("1000", false, log) })
			got := ran(calls())
			if err != nil || len(got) != len(tc.runs) {
				t.Fatalf("%v, ran %q", err, got)
			}
			for i, start := range tc.runs {
				if !strings.HasPrefix(got[i], start) || strings.HasPrefix(start, "doas") != strings.HasSuffix(got[i], " --detach "+path) {
					t.Errorf("ran %q", got[i])
				}
			}
		})
	}
	bothTools(t, true, fakeSudo{needsPassword, needsPassword, `echo 'sudo: 3 incorrect password attempts' >&2; exit 1`}, "exit 0")
	log, _ := os.Create(filepath.Join(t.TempDir(), "log"))
	defer log.Close()
	if err := startElevatedDaemon("1000", false, log); err == nil || !strings.Contains(err.Error(), "wasn't granted") {
		t.Errorf("a wrong password: %v", err)
	}
}

// The announcement comes before the work, which may have a spinner, and names the right tool.
func TestAStepNamesTheToolItWillUse(t *testing.T) {
	bothTools(t, true, fakeSudo{account: `echo 'Sorry, user u may not run sudo on h.' >&2; exit 1`}, "exit 0")
	for _, silent := range []bool{false, true} {
		stubRoot(t, false, "")
		withService(t, true, silent, func() error { os.Stdout.WriteString("WORK\n"); return nil })
		out := printed(t, func() { _ = daemonRestart(args{}) })
		said, work := strings.Index(out, "so masir uses doas."), strings.Index(out, "WORK")
		if said < 0 || said > work || strings.Contains(out, "sudo asks") || strings.Contains(out, "doas asks") == silent {
			t.Errorf("silent %v:\n%s", silent, out)
		}
	}
}

func TestHelpDoesNotAskSudo(t *testing.T) {
	calls := bothTools(t, true, fakeSudo{}, "")
	if got := elevationHelp(); got != "; asks for sudo or doas" || calls()[0] != "" {
		t.Errorf("help ends in %q after calling %q", got, calls())
	}
}

// Its silence is no refusal, and it is asked only once.
func TestASlowSudoIsNotARefusal(t *testing.T) {
	calls := bothTools(t, true, fakeSudo{"sleep 5; exit 1", "sleep 5; exit 1", becomeCommand}, becomeCommand)
	limit := askSudoLimit
	t.Cleanup(func() { askSudoLimit = limit })
	askSudoLimit = time.Second
	var err error
	printed(t, func() { err = asRootDo("true") })
	if got := calls(); err != nil || !slices.Equal(got, []string{"sudo -n -v", "sudo -- true"}) {
		t.Errorf("%v, called %q", err, got)
	}
}

func TestEnglishMessagesKeepTheRestOfTheLocale(t *testing.T) {
	for _, tc := range []struct{ env, want []string }{
		{[]string{"A=1", "LANG=de_DE.UTF-8", "LC_TIME=C"}, []string{"A=1", "LANG=de_DE.UTF-8", "LC_TIME=C", "LC_MESSAGES=C"}},
		{[]string{"LC_MESSAGES=fr"}, []string{"LC_MESSAGES=C"}},
		{[]string{"LANG=C", "LC_CTYPE=C", "LC_ALL=de_DE.UTF-8", "A=1"}, []string{"A=1", "LANG=de_DE.UTF-8", "LC_MESSAGES=C"}},
	} {
		if got := englishMessages(tc.env); !slices.Equal(got, tc.want) {
			t.Errorf("%q becomes %q, want %q", tc.env, got, tc.want)
		}
	}
}

// Without a terminal nothing can ask for a password, so masir doesn't say that something will.
func TestNoPromptIsPromisedWithoutATerminal(t *testing.T) {
	for _, terminal := range []bool{true, false} {
		fakeDoas(t, terminal, "exit 0")
		if got := elevationNote("1000", true); strings.Contains(got, "asks for your password") != terminal || !strings.Contains(got, "doas") {
			t.Errorf("terminal %v: %s", terminal, got)
		}
	}
}
