package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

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

			err := ensureCanUpdate("masir update geo")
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
	for _, running := range []bool{false, true} {
		cachedClient = &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
			return &pb.GetStatusResponse{Status: &pb.Status{XrayRunning: running}}, nil
		}}
		idle := running
		startElevatedDaemonFn = func(_ string, i bool, _ *os.File) error { idle = i; return nil }
		_ = printed(t, func() { _ = ensurePrivileged("masir needs it.") })
		if idle == running {
			t.Errorf("Xray running %v: the elevated daemon starts with idle=%v", running, idle)
		}
	}
}
