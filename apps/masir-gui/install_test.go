//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/service"
)

func autoTestApp(t *testing.T) (*app, string) {
	t.Helper()
	home := tempHome(t)
	t.Setenv("MASIR_CLI_INSTALL", "1")
	t.Setenv("MASIR_NO_CLI_INSTALL", "")
	t.Setenv("MASIR_APP_NAME", "")
	bin := filepath.Join(home, "Masir.app", "Contents", "Resources", "bin", "masir")
	writeExecutable(t, bin)
	a := newTestApp(ukServers())
	a.binary = bin
	a.refreshUI()
	a.cliFile = filepath.Join(home, "cli-install")
	a.refreshUI()
	return a, home
}

func TestAutoInstallCLILinksOnFirstLaunch(t *testing.T) {
	a, home := autoTestApp(t)
	a.autoInstallCLI()
	if !a.cli.installed || !a.cli.ours {
		t.Fatalf("status = %+v", a.cli)
	}
	link := filepath.Join(home, ".local", "bin", "masir")
	if _, err := os.Readlink(link); err != nil {
		t.Fatalf("no link: %v", err)
	}
	if markerCount(t, filepath.Join(home, ".zshrc")) != 1 {
		t.Fatalf("no PATH block")
	}
	if choice := a.cliChoice(); choice != "done" {
		t.Fatalf("choice = %q", choice)
	}

	// A later launch checks the status but does not add a second block.
	a.autoInstallCLI()
	if markerCount(t, filepath.Join(home, ".zshrc")) != 1 {
		t.Fatalf("the block was duplicated")
	}
	if !a.cli.installed || !a.cli.ours {
		t.Fatalf("status after the second launch = %+v", a.cli)
	}
}

func TestAutoInstallCLIRestoresAMissingPathBlock(t *testing.T) {
	a, home := autoTestApp(t)
	a.autoInstallCLI()
	zshrc := filepath.Join(home, ".zshrc")
	if markerCount(t, zshrc) != 1 {
		t.Fatalf("the first install wrote no block")
	}
	if err := os.Remove(zshrc); err != nil {
		t.Fatal(err)
	}
	a.autoInstallCLI()
	if markerCount(t, zshrc) != 1 {
		t.Fatalf("the missing PATH block was not restored")
	}
}

// The command is unremovable: an opt-out left by an older version is installed again.
func TestAutoInstallCLIReinstallsAfterAnOldOptOut(t *testing.T) {
	a, home := autoTestApp(t)
	if err := os.MkdirAll(filepath.Dir(a.cliFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.cliFile, []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.autoInstallCLI()
	if _, err := os.Lstat(filepath.Join(home, ".local", "bin", "masir")); err != nil {
		t.Fatalf("the command wasn't installed: %v", err)
	}
	if strings.TrimSpace(a.cliChoice()) != "done" {
		t.Fatalf("choice = %q", a.cliChoice())
	}
}

func TestAutoInstallCLISkipsADevCopy(t *testing.T) {
	a, home := autoTestApp(t)
	t.Setenv("MASIR_CLI_INSTALL", "")
	t.Setenv("MASIR_APP_NAME", "MasirSmoke")
	a.autoInstallCLI()
	if _, err := os.Lstat(filepath.Join(home, ".local", "bin", "masir")); !os.IsNotExist(err) {
		t.Fatalf("a dev copy installed the CLI: %v", err)
	}
	if a.cliChoice() != "" {
		t.Fatalf("a dev copy recorded a choice")
	}
}

// A service whose definition exists but whose process is stopped is not "Active", and
// the app offers to start it instead of quietly running a second daemon.
func TestSettingsShowsAStoppedServiceAndOffersToStartIt(t *testing.T) {
	f := ukServers()
	f.status.ServiceInstalled = true
	f.status.ServiceRunning = false
	f.status.ServiceEnabled = true
	a := newTestApp(f)
	readService = func() service.Info { return service.Info{Installed: true, Running: false, Enabled: true} }
	a.serviceChecked = time.Time{}
	a.refreshUI()
	a.openPage(settingsPath)
	tt := tester(a)
	if !tt.HasText("Stopped") {
		t.Fatalf("no stopped badge: %q", tt.Texts())
	}
	if !tt.HasText("Start Service") {
		t.Fatalf("no start action: %q", tt.Texts())
	}
}

// `masir daemon enable` and `daemon restart` also report a service that didn't answer in
// time. It is installed all the same, so the card shows that, next to the error.
func TestTheServiceCardIsReadAgainAfterAnError(t *testing.T) {
	oldInstall, oldStart, oldRead := installServiceFn, startServiceFn, readService
	t.Cleanup(func() { installServiceFn, startServiceFn, readService = oldInstall, oldStart, oldRead })
	info := service.Info{}
	a := newTestApp(ukServers())
	readService = func() service.Info { return info }
	a.binary = "test-masir"
	a.openPage(settingsPath)
	tt := newTestUI(a.view, panelWidth, 4000)
	tt.Advance(time.Second)

	installServiceFn = func(string) error {
		info = service.Info{Installed: true, Enabled: true}
		return errors.New("the service was installed but didn't answer")
	}
	if err := tt.Click("Install Service"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if tt.HasText("Install Service") || !tt.HasText("Start Service") {
		t.Fatalf("the card still offers to install: %q", tt.Texts())
	}
	if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != "Couldn't install the background service" {
		t.Fatalf("notices %q", a.notices)
	}

	a.notices = nil
	// After an install the app starts from the service's copy, which it looks for on this
	// machine. A test has none.
	a.binary = "test-masir"
	startServiceFn = func(string) error {
		info.Running = true
		return errors.New("the service was started but didn't answer")
	}
	if err := tt.Click("Start Service"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if tt.HasText("Start Service") || !a.status.GetServiceRunning() {
		t.Fatalf("the card still offers to start: %q", tt.Texts())
	}
	if len(a.notices) != 1 || a.noticeByID[a.notices[0]].title != "Couldn't start the background service" {
		t.Fatalf("notices %q", a.notices)
	}
}
