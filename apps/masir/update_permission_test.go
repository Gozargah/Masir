package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func TestUpdateAsksForPermissionBeforeItDownloads(t *testing.T) {
	client, writable, privileged, silent := cachedClient, writableDirFn, ensurePrivilegedFn, canElevateSilentlyFn
	t.Cleanup(func() {
		cachedClient, writableDirFn, ensurePrivilegedFn, canElevateSilentlyFn = client, writable, privileged, silent
	})
	for _, tc := range []struct {
		name                       string
		root, writable, silent     bool
		geoDir                     string
		wantElevation, wantRefusal bool
	}{
		{name: "the service updates its own files", root: true, geoDir: "/usr/local/lib/masir"},
		{name: "a copy in the home directory", writable: true, geoDir: "/home/me/masir"},
		{name: "a root-owned directory", silent: true, geoDir: "/usr/local/bin", wantElevation: true},
		{name: "a root-owned directory without a terminal", geoDir: "/usr/local/bin", wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cachedClient = &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
				return &pb.GetStatusResponse{Status: &pb.Status{Privileged: tc.root, GeoDir: tc.geoDir}}, nil
			}}
			writableDirFn = func(string) bool { return tc.writable }
			canElevateSilentlyFn = func() bool { return tc.silent }
			why := ""
			ensurePrivilegedFn = func(reason string) error { why = reason; return nil }

			err := ensureCanUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO, "masir update geo")
			if (why != "") != tc.wantElevation || (err != nil) != tc.wantRefusal {
				t.Fatalf("elevated for %q, err = %v", why, err)
			}
			if tc.wantElevation && !strings.Contains(why, tc.geoDir) {
				t.Errorf("the reason doesn't name the directory: %q", why)
			}
		})
	}
}

func TestTheElevatedDaemonGoesOnAsTheOneItReplaces(t *testing.T) {
	client, start, wait, asRoot := cachedClient, startElevatedDaemonFn, privilegedWait, elevated
	t.Cleanup(func() { cachedClient, startElevatedDaemonFn, privilegedWait, elevated = client, start, wait, asRoot })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	elevated = func() bool { return true }
	privilegedWait = func(func() bool, time.Duration, string) error { return context.Canceled }
	for _, tc := range []struct {
		name           string
		power, running bool
		idle           bool
	}{
		{name: "started for this command", idle: true},
		{name: "on", power: true, running: true},
		{name: "always-on proxy only", running: true},
		{name: "on, but Xray couldn't start", power: true},
	} {
		cachedClient = &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
			return &pb.GetStatusResponse{Status: &pb.Status{XrayRunning: tc.running, Settings: &pb.Settings{Power: tc.power}}}, nil
		}}
		idle := !tc.idle
		startElevatedDaemonFn = func(_ string, i bool, _ *os.File) error { idle = i; return nil }
		_ = printed(t, func() { _ = ensurePrivileged("masir needs it.") })
		if idle != tc.idle {
			t.Errorf("%s: the elevated daemon starts with idle=%v", tc.name, idle)
		}
	}
}

func TestWhatAnUpdateAsksPermissionFor(t *testing.T) {
	client, writable, privileged, silent := cachedClient, writableDirFn, ensurePrivilegedFn, canElevateSilentlyFn
	t.Cleanup(func() {
		cachedClient, writableDirFn, ensurePrivilegedFn, canElevateSilentlyFn = client, writable, privileged, silent
	})
	const geo = "/home/me/masir"
	st := &pb.Status{GeoDir: geo, Settings: &pb.Settings{}}
	cachedClient = &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
		return &pb.GetStatusResponse{Status: st}, nil
	}}
	canElevateSilentlyFn = func() bool { return true }
	why := ""
	ensurePrivilegedFn = func(reason string) error { why = reason; return nil }
	ask := func(target pb.UpdateTarget) string {
		t.Helper()
		why = ""
		if err := ensureCanUpdate(target, "masir update"); err != nil {
			t.Fatal(err)
		}
		return why
	}

	// The data is the person's; only the program is in a directory of root's.
	writableDirFn = func(dir string) bool { return dir == geo }
	if got := ask(pb.UpdateTarget_UPDATE_TARGET_GEO); got != "" {
		t.Errorf("updating the data asked for permission: %q", got)
	}
	if got := ask(pb.UpdateTarget_UPDATE_TARGET_MASIR); got == "" || strings.Contains(got, "TUN") {
		t.Errorf("updating the program: %q", got)
	}
	st.Settings = &pb.Settings{Power: true, Tun: true}
	// The reason is shown only when sudo asks. When it doesn't, the tunnel is announced alone.
	if out := printed(t, func() { ask(pb.UpdateTarget_UPDATE_TARGET_MASIR) }); !strings.Contains(out, "TUN mode") {
		t.Errorf("a tunnel that comes on without a prompt isn't announced: %q", out)
	}
	interactiveFn = func() bool { return true }
	t.Cleanup(func() { interactiveFn = ui.Interactive })
	canElevateSilentlyFn = func() bool { return false }
	if got := ask(pb.UpdateTarget_UPDATE_TARGET_MASIR); !strings.Contains(got, "TUN mode") {
		t.Errorf("the prompt's reason leaves out the tunnel: %q", got)
	}
}
