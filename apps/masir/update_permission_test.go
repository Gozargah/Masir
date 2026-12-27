package main

import (
	"strings"
	"testing"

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
