package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
)

// rootTools reports which tools that make masir root on Unix are here. A script called sudo
// counts only where there is no doas.
func rootTools() (sudo, doas bool) {
	path, err := lookPath("sudo")
	_, noDoas := lookPath("doas")
	doas = noDoas == nil
	return err == nil && !(doas && isScript(path)), doas
}

// elevator is the tool that makes masir root: sudo, or doas where there is no sudo or where
// sudo refuses this account or, when masir is about to run it, argv. It is "" when neither is
// installed.
func elevator(argv ...string) string {
	switch sudo, doas := rootTools(); {
	case sudo && doas && sudoRefuses(argv):
		return "doas"
	case sudo:
		return "sudo"
	case doas:
		return "doas"
	}
	return ""
}

// chooseElevator is elevator for argv, which runs next. It says so, once, when that is doas
// although sudo is here.
func chooseElevator(argv ...string) string {
	tool := elevator(argv...)
	if tool == "doas" && sudoAnswer.refusal != "" && !sudoAnswer.told {
		sudoAnswer.told = true
		ui.Info(sudoAnswer.refusal + ", so masir uses doas.")
	}
	return tool
}

// sudoAnswer is what this masir command has learned about sudo, where doas is installed too.
// After a refusal it asks doas until it ends: nobody types a password for the same refusal twice.
var sudoAnswer struct {
	asked   bool   // about the account
	refusal string // what sudo doesn't allow, or ""
	told    bool
	slow    bool // it took too long to answer
}

const (
	refusedAccount = "sudo doesn't allow this account"
	refusedCommand = "sudo doesn't allow this account to run this command"
)

// sudoRefuses reports whether sudo is known to refuse this account or argv, as far as it tells
// without a password: `-v` refuses an account that has no rules before it asks for one, in
// every sudo and in sudo-rs. For a single command it only tells when it needs no password; the
// rest shows when it runs (sudoRefused). sudo reports an account without rules to the
// administrator, so this is only for when masir is about to need root.
func sudoRefuses(argv []string) bool {
	if elevated() || sudoAnswer.refusal != "" {
		return sudoAnswer.refusal != ""
	}
	if !sudoAnswer.asked {
		sudoAnswer.asked = true
		if said, err := askSudo("-v"); err != nil && sudoRefusal.MatchString(said) {
			sudoAnswer.refusal = refusedAccount
			return true
		}
	}
	if len(argv) == 0 {
		return false
	}
	said, err := askSudo(append([]string{"-l", "--"}, argv...)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && (said == "" || sudoRefusal.MatchString(said)) {
		sudoAnswer.refusal = refusedCommand // sudo lists nothing and exits with 1
	}
	return sudoAnswer.refusal != ""
}

// askSudoLimit is how long sudo may take to answer. Tests shorten it.
var askSudoLimit = 3 * time.Second

var errSudoIsSlow = errors.New("sudo didn't answer in time")

// askSudo asks sudo something that needs no password. A slow one isn't asked again: sudo looks
// its own host name up, which takes 10 seconds while DNS is down, for every question. It runs as
// root, so masir can't end it and leaves it to finish.
func askSudo(args ...string) (string, error) {
	if sudoAnswer.slow {
		return "", errSudoIsSlow
	}
	cmd := exec.Command("sudo", append([]string{"-n"}, args...)...)
	cmd.Env = englishMessages(os.Environ())
	out, err := answerWithin(askSudoLimit, cmd)
	if errors.Is(err, errElevatorIsSlow) {
		sudoAnswer.slow = true
		return "", errSudoIsSlow
	}
	return out, err
}

var errElevatorIsSlow = errors.New("the command didn't answer in time")

// answerWithin runs a question to sudo or doas that needs no password. Either runs as root,
// so masir can't end a slow one and leaves it to finish. It stays in masir's process group,
// where sudo finds the terminal its remembered password belongs to.
func answerWithin(limit time.Duration, cmd *exec.Cmd) (string, error) {
	var out []byte
	done := make(chan error, 1)
	go func() {
		var err error
		out, err = cmd.CombinedOutput()
		done <- err
	}()
	select {
	case err := <-done:
		return strings.TrimSpace(string(out)), err
	case <-time.After(limit):
	case <-appCtx.Done():
	}
	return "", errElevatorIsSlow
}

// sudoRefusal is what sudo and sudo-rs say when the account or the command isn't allowed. A
// wrong password, a missing terminal and a cancelled prompt read differently, and exit with 1 too.
var sudoRefusal = regexp.MustCompile(`(?m)^(sudo: )?(Sorry, user .+ (may not run sudo on|is not allowed to execute) |` +
	`.+ is not (in the sudoers file|allowed to run sudo on )|I.m sorry .+ I.m afraid I can.t do that)`)

// sudoNoTerminal is what sudo and sudo-rs say when they have to ask for the password and there
// is no terminal; the last one is sudo's before 1.8.29.
var sudoNoTerminal = regexp.MustCompile(`(?im)^sudo: (a terminal is required|a password is required|` +
	`interactive authentication is required|no tty present and no askpass program specified)`)

// sudosLastLines is sudo's own lines at the end of said. When it can't ask for the password it
// ends with them, whatever came before, such as its lecture; after a command that ran, the
// command has the last word.
func sudosLastLines(said string) string {
	lines := strings.SplitAfter(strings.TrimRight(said, "\n"), "\n")
	first := len(lines)
	for first > 0 && strings.HasPrefix(lines[first-1], "sudo: ") {
		first--
	}
	return strings.Join(lines[first:], "")
}

// sudoAsksInVain is the failure when sudo, which said said, couldn't ask for the password to run
// argv, and nil when something else went wrong.
func sudoAsksInVain(said string, argv []string) error {
	if canAskPassword() || !sudoNoTerminal.MatchString(said) {
		return nil
	}
	return needsTerminal("sudo", "let sudoers allow it with `NOPASSWD`", argv)
}

// sudoCommand is `sudo flags -- argv`. masir reads what sudo says where doas can follow a refusal
// and where there is no terminal. With doas it also mustn't try to ask without one; sudo alone
// may, as Touch ID and a graphical askpass need no terminal.
func sudoCommand(argv []string, flags ...string) *exec.Cmd {
	_, doas := rootTools()
	if doas && !canAskPassword() {
		flags = append(flags, "-n")
	}
	cmd := exec.Command("sudo", slices.Concat(flags, []string{"--"}, argv)...)
	if doas || !canAskPassword() {
		cmd.Env = englishMessages(os.Environ())
	}
	return cmd
}

// sudoRefused reports whether sudo, which ended with err and said said, refused to run argv
// and doas is there to try instead.
func sudoRefused(err error, said string) bool {
	var exit *exec.ExitError
	if _, doas := rootTools(); !doas || !errors.As(err, &exit) || !sudoRefusal.MatchString(said) {
		return false
	}
	sudoAnswer.refusal = refusedCommand
	if strings.Contains(said, " is not in the sudoers file") {
		sudoAnswer.refusal = refusedAccount
	}
	return true
}

// englishMessages is env with programs' messages in English and the rest of the locale as it is.
func englishMessages(env []string) []string {
	all := ""
	for _, v := range env {
		if value, ok := strings.CutPrefix(v, "LC_ALL="); ok {
			all = value
		}
	}
	env = slices.DeleteFunc(slices.Clone(env), func(v string) bool {
		// LC_ALL overrides every other one, so without it they mustn't show through.
		return strings.HasPrefix(v, "LC_ALL=") || strings.HasPrefix(v, "LC_MESSAGES=") ||
			all != "" && (strings.HasPrefix(v, "LC_") || strings.HasPrefix(v, "LANG="))
	})
	if all != "" {
		env = append(env, "LANG="+all)
	}
	return append(env, "LC_MESSAGES=C")
}

// isScript tells a stand-in for sudo from sudo itself. Alpine's doas-sudo-shim is one: it hands
// its arguments to doas and knows only some of sudo's flags, so masir asks doas directly.
// Sudo's own file often can't be read, and then it is no script. Tests replace it.
var isScript = func(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 2)
	_, err = io.ReadFull(f, head)
	return err == nil && string(head) == "#!"
}

// canAskPassword reports whether doas could ask: it opens the terminal itself, wherever the
// output goes.
var canAskPassword = func() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	tty.Close()
	return true
}

// runDoas runs argv as root through doas, which asks for the password on the terminal. Without
// one, -n makes it say so at once. A failure of the command itself has been explained by the
// command, so the error reports nothing more; a refusal by doas is explained here.
func runDoas(argv []string, stdout *os.File) error {
	flags := []string{"--"}
	if !canAskPassword() {
		flags = []string{"-n", "--"}
	}
	cmd := exec.Command("doas", append(flags, argv...)...)
	said := &toolWords{prefix: "doas: ", command: os.Stderr}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, said
	cmd.WaitDelay = time.Second // what the command leaves running may keep its stderr
	err := cmd.Run()
	if !said.own() {
		_ = said.release()
	}
	var exit *exec.ExitError
	switch {
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return nil
	case !errors.As(err, &exit):
		return fmt.Errorf("run doas: %w", err)
	case interrupted(exit):
		return context.Canceled
	case said.own():
		return doasFailure(said.held.String(), argv)
	}
	return errReported
}

// interrupted reports whether Ctrl-C ended a program. masir gets the same signal, but doas can
// be gone before masir has noticed its own.
func interrupted(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGINT
}

// toolWords passes on what the command run by doas writes to stderr, and keeps what doas itself
// says: lines that start with its name. Both exit with 1, and only these words tell a refusal
// from a command that failed.
type toolWords struct {
	prefix  string // "doas: "
	command io.Writer
	held    bytes.Buffer
	passing bool
}

func (w *toolWords) own() bool { return !w.passing && strings.HasPrefix(w.held.String(), w.prefix) }

// toolPrompt is the question for the password and the end of its line. Where doas asks through
// PAM, as on FreeBSD, both go to stderr, ahead of what it says about the answer.
var toolPrompt = regexp.MustCompile(`(?i)^(\s*|[^\n]*password[^\n]*:\s*)$`)

func (w *toolWords) Write(p []byte) (int, error) {
	if w.passing {
		return w.command.Write(p)
	}
	w.held.Write(p)
	if toolPrompt.MatchString(w.held.String()) {
		return len(p), w.release()
	}
	for line := range strings.Lines(w.held.String()) {
		// It can arrive in pieces, so a beginning of the prefix or the prompt waits for the rest.
		if !strings.HasPrefix(line, w.prefix) && !strings.HasPrefix(w.prefix, line) && !strings.HasPrefix("password:", strings.ToLower(line)) {
			w.passing = true
			if err := w.release(); err != nil {
				return 0, err
			}
			break
		}
	}
	return len(p), nil
}

// release passes on what is held.
func (w *toolWords) release() error {
	_, err := w.held.WriteTo(w.command)
	return err
}

var (
	doasNeedsTerminal = regexp.MustCompile(`(?i)tty is required|auth\w+ required`)
	doasWrongPassword = regexp.MustCompile(`(?i)auth\w+ failed`)
	doasForbids       = regexp.MustCompile(`(?i)not permitted`)
	doasHasNoRules    = regexp.MustCompile(`(?i)not enabled|config file|syntax error|writable by group|not owned by root`)
)

// doasFailure is why doas, which said said, didn't run argv.
func doasFailure(said string, argv []string) error {
	said = strings.TrimSpace(strings.ReplaceAll(said, "doas: ", ""))
	switch {
	case doasNeedsTerminal.MatchString(said):
		return needsTerminal("doas", "let doas.conf allow it with `nopass`", argv)
	case doasWrongPassword.MatchString(said):
		return fail("doas didn't accept the password")
	case doasForbids.MatchString(said):
		err := byHand("doas doesn't allow this account to run masir as root.", "Add a rule for it to doas.conf, or", argv)
		if sudoAnswer.refusal != "" {
			err = byHand("Neither sudo nor doas allows this account to run masir as root.", "Add a rule for it to sudoers or doas.conf, or", argv)
		}
		if len(argv) > 0 {
			err.details = "Refused: " + strings.Join(argv, " ")
		}
		return err
	case doasHasNoRules.MatchString(said):
		headline := "This needs root, and doas isn't set up on this system."
		if sudoAnswer.refusal != "" {
			headline = sudoAnswer.refusal + ", and doas isn't set up on this system."
		}
		err := byHand(headline, "Set up doas.conf, or", argv)
		err.details = said
		return err
	}
	return fail("doas failed: %s", said)
}

// needsTerminal is the failure when tool has to ask for the password and can't. rule is how its
// configuration makes that unnecessary.
func needsTerminal(tool, rule string, argv []string) error {
	return byHand("This needs root, and "+tool+" can ask for your password only in a terminal.",
		"Run it in a terminal (over SSH, with `ssh -t`), "+rule+", or", argv)
}

// noElevator is the failure when nothing here can make masir root to run argv.
func noElevator(argv []string) error {
	const headline = "This needs root, and neither sudo nor doas is installed."
	if containedFn() && asRootByHand(argv) == "" {
		return &userError{headline: headline, advice: containerRootAdvice}
	}
	return byHand(headline, "Install one of them, or", argv)
}

// byHand is a failure whose way out is the command that root can run instead of argv; text
// leads to it.
func byHand(headline, text string, argv []string) *userError {
	if cmd := asRootByHand(argv); cmd != "" {
		return &userError{headline: headline, advice: advice{text + " run this as root:", []string{cmd}}}
	}
	return &userError{headline: headline, advice: advice{text + " install the masir service once as root:",
		[]string{"masir daemon enable --user " + currentUser()}}}
}
