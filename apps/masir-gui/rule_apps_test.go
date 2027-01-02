package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/appresolve"
)

func TestInstalledRuleAppsNeverIncludeRunningServices(t *testing.T) {
	installed := []ruleApp{{Name: "Safari", Path: "/Applications/Safari.app/"}, {Name: "Terminal", Path: "/System/Applications/Utilities/Terminal.app/"}}
	running := []ruleApp{{Name: "appleaccountd", Path: "/usr/libexec/appleaccountd"}, {Name: "Safari Web Content", Path: "/Applications/Safari.app/Contents/Frameworks/WebKit.app/Contents/MacOS/WebKit"}}
	got := mergeInstalledRuleApps(installed, running, "darwin")
	if len(got) != 2 || got[0].Name != "Safari" || !got[0].Running || got[1].Running {
		t.Fatalf("wrong installed catalog: %+v", got)
	}
	windows := mergeInstalledRuleApps([]ruleApp{{Name: "Browser", Path: `C:\Program Files\Browser\Browser.exe`}, {Name: "Duplicate", Path: `c:\program files\browser\browser.exe`}}, []ruleApp{{Path: `c:\PROGRAM FILES\Browser\Browser.exe`}, {Path: `C:\Windows\System32\svchost.exe`}}, "windows")
	if len(windows) != 1 || !windows[0].Running {
		t.Fatalf("windows identity: %+v", windows)
	}
}
func TestDesktopExecutableResolvesLaunchers(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	flatpak := write("spotify.desktop", "[Desktop Entry]\nName=Spotify\nExec=/usr/bin/flatpak run --command=spotify com.spotify.Client\n")
	if got := desktopExecutable(flatpak, nil); got != "" {
		t.Errorf("unverified Flatpak entry resolved to %q", got)
	}
	shell := write("shell.desktop", "[Desktop Entry]\nName=Shell\nExec=sh -c 'spotify --uri=%U'\n")
	if got := desktopExecutable(shell, nil); got != "" {
		t.Errorf("shell entry resolved to %q; want it left out of the list", got)
	}
	if runtime.GOOS != "windows" {
		if probe, err := exec.LookPath("ls"); err == nil {
			plain := write("ls.desktop", "[Desktop Entry]\nName=Ls\nExec="+probe+" %U\n")
			// Resolution follows symlinks; compare with the resolved probe (a
			// BusyBox host reports /bin/busybox for /bin/ls).
			want := probe
			if real, err := filepath.EvalSymlinks(probe); err == nil {
				want = real
			}
			if got := desktopExecutable(plain, nil); got != want {
				t.Errorf("plain entry resolved to %q; want %q", got, want)
			}
		}
	}
}

func TestMergeInstalledRuleAppsMatchesFlatpakBasenames(t *testing.T) {
	installed := []ruleApp{{Name: "Spotify", Path: "spotify"}}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/app/bin/spotify", true},
		{"/var/lib/flatpak/app/com.spotify.Client/x86_64/stable/revision/files/bin/spotify", true},
		{"/app/bin/spotify-helper", false},
	} {
		got := mergeInstalledRuleApps(installed, []ruleApp{{Path: tc.path}}, "linux")
		if len(got) != 1 || got[0].Running != tc.want {
			t.Errorf("running %q: got %+v, want Running=%v", tc.path, got, tc.want)
		}
	}
}

func TestObservedValueFillsUnresolvableEntry(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bitwarden_bitwarden.desktop")
	if err := os.WriteFile(p, []byte("[Desktop Entry]\nName=Bitwarden\nExec=/snap/bin/bitwarden %U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	observed := map[appresolve.Scope][]string{{Kind: "snap", ID: "bitwarden"}: {"bitwarden", "python3"}}
	if got := desktopExecutable(p, observed); got != "bitwarden" {
		t.Errorf("observed value = %q, want bitwarden (the interpreter is skipped)", got)
	}
	if got := desktopExecutable(p, nil); got != "" {
		t.Errorf("without an observation = %q, want empty", got)
	}
}
