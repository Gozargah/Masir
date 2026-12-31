package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// printed returns what fn writes to stdout and stderr.
func printed(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out, errOut := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = out, errOut }()
	fn()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func withService(t *testing.T, running, silent bool, restart func() error) {
	t.Helper()
	remote := remoteSession
	t.Cleanup(func() { remoteSession = remote })
	remoteSession = func() bool { return false } // whoever runs the tests may use SSH
	installed, alive, serviceAlive, elevate, oldRestart, oldWait := serviceIsInstalled, daemonAliveFn, serviceAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn
	t.Cleanup(func() {
		serviceIsInstalled, daemonAliveFn, serviceAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn = installed, alive, serviceAlive, elevate, oldRestart, oldWait
	})
	serviceIsInstalled = func() bool { return true }
	daemonAliveFn = func() bool { return running }
	serviceAliveFn = daemonAliveFn
	canElevateSilentlyFn = func() bool { return silent }
	restartServiceFn = restart
	waitServiceReadyFn = func(string) error { return nil }
}

func TestAPasswordPromptIsAnnouncedBeforeTheWork(t *testing.T) {
	withService(t, true, false, func() error {
		os.Stdout.WriteString("PROMPT\n")
		return nil
	})
	out := printed(t, func() {
		if err := daemonRestart(args{}); err != nil {
			t.Error(err)
		}
	})
	said, prompt, done := strings.Index(out, elevationAsk()), strings.Index(out, "PROMPT"), strings.Index(out, "Service restarted.")
	if said < 0 || said > prompt || prompt > done {
		t.Errorf("want the announcement, the prompt, then the result:\n%s", out)
	}
}

func TestARefusedPasswordIsReportedOnce(t *testing.T) {
	withService(t, false, false, func() error { return errReported })
	out := printed(t, func() {
		if err := daemonStart(args{}); !errors.Is(err, errReported) {
			t.Errorf("err = %v", err)
		}
	})
	if strings.Count(out, "Couldn't start the service") != 1 || strings.Contains(out, "is running") {
		t.Errorf("out:\n%s", out)
	}
}

func TestStartLeavesARunningServiceAlone(t *testing.T) {
	withService(t, true, true, func() error {
		t.Error("a running service was restarted")
		return nil
	})
	if out := printed(t, func() { _ = daemonStart(args{}) }); !strings.Contains(out, "already running") {
		t.Errorf("out:\n%s", out)
	}
}

// The service's daemon opens its socket before it has booted, and may still crash.
func TestStartWaitsForAServiceThatIsBooting(t *testing.T) {
	withService(t, true, true, func() error {
		t.Error("a booting service was restarted")
		return nil
	})
	waitServiceReadyFn = func(string) error { return errors.New("no answer") }
	code := 0
	start := func() {
		code = 0
		if err := daemonStart(args{}); err != nil {
			code = report(err)
		}
	}
	out := printed(t, start)
	if code != 1 || strings.Contains(out, "already running") || !strings.Contains(out, "hasn't answered yet") || !strings.Contains(out, "Its log is in ") {
		t.Errorf("exit %d\n%s", code, out)
	}
	waitServiceReadyFn = func(string) error { return context.Canceled }
	if out = printed(t, start); code != 130 || strings.Contains(out, "answered") {
		t.Errorf("after quitting: exit %d\n%s", code, out)
	}
}

// A daemon the person runs by hand answers on their own socket. It isn't the service.
func TestStartIsNotFooledByAnotherDaemon(t *testing.T) {
	starts := 0
	withService(t, false, true, func() error { starts++; return nil })
	daemonAliveFn = func() bool { return true }
	out := printed(t, func() {
		if err := daemonStart(args{}); err != nil {
			t.Error(err)
		}
	})
	if starts != 1 || !strings.Contains(out, "The masir service is running.") {
		t.Errorf("started %d times\n%s", starts, out)
	}
}

func TestMenuNeedsATerminal(t *testing.T) {
	if err := menu(); err == nil { // tests have no terminal
		t.Error("the menu ran without a terminal")
	}
}
