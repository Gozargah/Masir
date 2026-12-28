package main

import (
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
	installed, alive, elevate, oldRestart, oldWait := serviceIsInstalled, daemonAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn
	t.Cleanup(func() {
		serviceIsInstalled, daemonAliveFn, canElevateSilentlyFn, restartServiceFn, waitServiceReadyFn = installed, alive, elevate, oldRestart, oldWait
	})
	serviceIsInstalled = func() bool { return true }
	daemonAliveFn = func() bool { return running }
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
	said, prompt, done := strings.Index(out, elevationAsk), strings.Index(out, "PROMPT"), strings.Index(out, "Service restarted.")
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

func TestMenuNeedsATerminal(t *testing.T) {
	if err := menu(); err == nil { // tests have no terminal
		t.Error("the menu ran without a terminal")
	}
}
