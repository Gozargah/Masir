//go:build darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

// silentLaunchd puts a stand-in launchctl first, and alone, on PATH: it answers what script
// says for its first argument and otherwise never ends. The definition is a file of the test.
func silentLaunchd(t *testing.T, script string) (definition string) {
	t.Helper()
	dir := t.TempDir()
	text := "#!/bin/sh\ntrap '' TERM INT HUP\n" + script + "\nexec /bin/sleep 600\n"
	if err := os.WriteFile(filepath.Join(dir, "launchctl"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	definition = filepath.Join(dir, "com.masir.masird.plist")
	oldPath, oldXattr, oldLimit := darwinDefinitionPath, darwinClearXattr, service.CommandLimit
	t.Cleanup(func() {
		darwinDefinitionPath, darwinClearXattr, service.CommandLimit = oldPath, oldXattr, oldLimit
	})
	darwinDefinitionPath = func() string { return definition }
	darwinClearXattr = func(string) {}
	service.CommandLimit = 2 * time.Second
	return definition
}

func noAnswerWithin(t *testing.T, change func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- change() }()
	select {
	case err := <-done:
		if !errors.Is(err, service.ErrNoAnswer) {
			t.Fatalf("err = %v, want %v", err, service.ErrNoAnswer)
		}
		if said, _ := describe(err); said != noServiceAnswer {
			t.Fatalf("a person reads %q", said)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for a launchctl that never ends")
	}
}

func TestInstallEndsWhenLaunchdNeverAnswers(t *testing.T) {
	for name, script := range map[string]string{
		"print": "",
		// launchd has no such job, and then never answers the load.
		"bootstrap": `[ "$1" = print ] && exit 113`,
	} {
		t.Run(name, func(t *testing.T) {
			definition := silentLaunchd(t, script)
			noAnswerWithin(t, func() error { return installService("/bin/masir", "501") })
			if _, err := os.Stat(definition); !os.IsNotExist(err) {
				t.Fatalf("the failed install left its definition: %v", err)
			}
		})
	}
}

// No answer is not "it isn't running": the definition that is there stays.
func TestAChangedDefinitionIsNotWrittenWhenLaunchdNeverAnswers(t *testing.T) {
	definition := silentLaunchd(t, "")
	if err := os.WriteFile(definition, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	noAnswerWithin(t, func() error { return applyServiceDefinition(definition, "new", true) })
	if got, _ := os.ReadFile(definition); string(got) != "old" {
		t.Fatalf("definition = %q", got)
	}
}

// Removing keeps the definition: launchd may still have the job.
func TestUnloadingFailsWhenLaunchdNeverAnswers(t *testing.T) {
	silentLaunchd(t, `[ "$1" = print ] && exit 0`)
	noAnswerWithin(t, bootout)
}
