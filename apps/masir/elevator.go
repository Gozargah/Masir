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
	"strings"
	"syscall"
	"time"
)

// elevator is the tool that makes masir root on Unix: sudo, or doas where there is no sudo.
// It is "" when neither is installed.
func elevator() string {
	sudo, err := lookPath("sudo")
	if err == nil && !isScript(sudo) {
		return "sudo"
	}
	if _, err := lookPath("doas"); err == nil {
		return "doas"
	}
	if sudo != "" && err == nil {
		return "sudo" // a script of the person's own, with nothing else to ask
	}
	return ""
}

// isScript tells a stand-in for sudo from sudo itself. Alpine's doas-sudo-shim is one: it hands
// its arguments to doas and knows only some of sudo's flags, so masir asks doas directly.
// Sudo's own file often can't be read, and then it is no script.
func isScript(path string) bool {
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
	said := &doasWords{command: os.Stderr}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, said
	cmd.WaitDelay = time.Second // what the command leaves running may keep its stderr
	err := cmd.Run()
	said.flush()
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

// doasWords passes on what the command run by doas writes to stderr, and keeps what doas
// itself says: "doas: " and the reason. Both exit with 1, and only these words tell a refusal
// from a command that failed.
type doasWords struct {
	command io.Writer
	held    bytes.Buffer
	passing bool
}

const doasPrefix = "doas: "

// doasPrompt is the question for the password and the end of its line. Where doas asks through
// PAM, as on FreeBSD, both go to stderr, ahead of what it says about the answer.
var doasPrompt = regexp.MustCompile(`(?i)^(\s*|[^\n]*password[^\n]*:\s*)$`)

func (w *doasWords) own() bool { return !w.passing && strings.HasPrefix(w.held.String(), doasPrefix) }

func (w *doasWords) Write(p []byte) (int, error) {
	if w.passing {
		return w.command.Write(p)
	}
	w.held.Write(p)
	if doasPrompt.MatchString(w.held.String()) {
		_, err := w.held.WriteTo(w.command)
		return len(p), err
	}
	// It can arrive in pieces, so a beginning of the prefix or the prompt waits for the rest.
	have := w.held.String()
	if !strings.HasPrefix(have, doasPrefix) && !strings.HasPrefix(doasPrefix, have) && !strings.HasPrefix("password:", strings.ToLower(have)) {
		w.passing = true
		if _, err := w.held.WriteTo(w.command); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// flush lets go of a beginning that turned out not to be doas's.
func (w *doasWords) flush() {
	if !w.own() {
		_, _ = w.held.WriteTo(w.command)
	}
}

var (
	doasNeedsTerminal = regexp.MustCompile(`(?i)tty is required|auth\w+ required`)
	doasWrongPassword = regexp.MustCompile(`(?i)auth\w+ failed`)
	doasForbids       = regexp.MustCompile(`(?i)not permitted`)
	doasHasNoRules    = regexp.MustCompile(`(?i)not enabled|config file|syntax error|writable by group|not owned by root`)
)

// doasFailure is why doas, which said said, didn't run argv.
func doasFailure(said string, argv []string) error {
	said = strings.TrimSpace(strings.ReplaceAll(said, doasPrefix, ""))
	switch {
	case doasNeedsTerminal.MatchString(said):
		return byHand("This needs root, and doas can ask for your password only in a terminal.",
			"Run it in a terminal (over SSH, with `ssh -t`), let doas.conf allow it with `nopass`, or", argv)
	case doasWrongPassword.MatchString(said):
		return fail("doas didn't accept the password")
	case doasForbids.MatchString(said):
		err := byHand("doas doesn't allow this account to run masir as root.", "Add a rule for it to doas.conf, or", argv)
		if len(argv) > 0 {
			err.details = "Refused: " + strings.Join(argv, " ")
		}
		return err
	case doasHasNoRules.MatchString(said):
		err := byHand("This needs root, and doas isn't set up on this system.", "Set up doas.conf, or", argv)
		err.details = said
		return err
	}
	return fail("doas failed: %s", said)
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
