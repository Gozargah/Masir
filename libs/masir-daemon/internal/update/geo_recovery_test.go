package update

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func setupManagedGeo(t *testing.T, ip, site string) (dir string, meta []byte) {
	t.Helper()
	dir = t.TempDir()
	writePair(t, dir, map[string]string{"geoip.dat": ip, "geosite.dat": site})
	if err := geopack.Record(dir); err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile(filepath.Join(dir, geopack.InstalledName))
	if err != nil {
		t.Fatal(err)
	}
	return dir, meta
}

func prepareSwap(t *testing.T, dir, ip, site string) {
	t.Helper()
	src := t.TempDir()
	writePair(t, src, map[string]string{"geoip.dat": ip, "geosite.dat": site})
	if err := writeGeoMarker(dir, geoMarkerPreparing); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		dst := filepath.Join(dir, name)
		if err := stageGeoFile(filepath.Join(src, name), dst); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if _, err := backupGeoFile(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeGeoMarker(dir, geoMarkerSwap); err != nil {
		t.Fatal(err)
	}
}

func assertNoGeoArtifacts(t *testing.T, dir string) {
	t.Helper()
	names := []string{geoMarkerName, geoMarkerName + ".new"}
	for _, name := range append(geoLocalNames(), geopack.InstalledName) {
		names = append(names, name+".new", name+".old")
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("stale artifact %s: %v", name, err)
		}
	}
}

func TestRecoverGeoRestoresOldPairAfterInterruptedSwap(t *testing.T) {
	for _, renamed := range []int{0, 1, 2} {
		t.Run([]string{"before rename", "one file renamed", "both files renamed"}[renamed], func(t *testing.T) {
			assets, oldMeta := setupManagedGeo(t, "old ip", "old site")
			prepareSwap(t, assets, "new ip", "new site")
			names := []string{"geoip.dat", "geosite.dat"}
			for i := 0; i < renamed; i++ {
				dst := filepath.Join(assets, names[i])
				if err := renameGeoFile(dst+".new", dst); err != nil {
					t.Fatal(err)
				}
			}
			if err := RecoverGeo(assets); err != nil {
				t.Fatal(err)
			}
			if err := RecoverGeo(assets); err != nil {
				t.Fatalf("second recovery: %v", err)
			}
			for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
				got, err := os.ReadFile(filepath.Join(assets, name))
				if err != nil || string(got) != want {
					t.Fatalf("%s = %q (%v), want old pair", name, got, err)
				}
			}
			gotMeta, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName))
			if err != nil || string(gotMeta) != string(oldMeta) {
				t.Fatalf("metadata = %s (%v), want old provenance", gotMeta, err)
			}
			if managed, err := geopack.Managed(assets); err != nil || !managed {
				t.Fatalf("restored pair not managed: %v, %v", managed, err)
			}
			assertNoGeoArtifacts(t, assets)
		})
	}
}

func TestRecoverGeoKeepsCommittedNewPair(t *testing.T) {
	assets, _ := setupManagedGeo(t, "old ip", "old site")
	prepareSwap(t, assets, "new ip", "new site")
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		dst := filepath.Join(assets, name)
		if err := renameGeoFile(dst+".new", dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	// Crash after metadata committed, before the marker and backups were removed.
	if err := RecoverGeo(assets); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want committed new pair", name, got, err)
		}
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("new pair provenance = %v, %v", managed, err)
	}
	assertNoGeoArtifacts(t, assets)
}

func TestRecoverGeoDiscardsPreparingTransaction(t *testing.T) {
	assets, _ := setupManagedGeo(t, "old ip", "old site")
	if err := writeGeoMarker(assets, geoMarkerPreparing); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat.new"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat.old"), []byte("partial backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RecoverGeo(assets); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v): preparing transaction changed active data", name, got, err)
		}
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active pair = %v, %v", managed, err)
	}
	assertNoGeoArtifacts(t, assets)
}

func TestRecoverGeoRestoresLegacyBackupWithoutMarker(t *testing.T) {
	assets, _ := setupManagedGeo(t, "old ip", "old site")
	// Simulate the old in-place updater crashing after renaming both files to .old
	// and copying only the first new file.
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if err := os.Rename(filepath.Join(assets, name), filepath.Join(assets, name+".old")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat"), []byte("new ip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RecoverGeo(assets); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want old pair", name, got, err)
		}
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("restored legacy pair = %v, %v", managed, err)
	}
	assertNoGeoArtifacts(t, assets)
}

func TestGeoRollbackRestoresEmptyPreviousFileAndCleansArtifacts(t *testing.T) {
	gh := newFakeGitHub(t)
	geosite, geoip := []byte("new site"), []byte("new ip")
	gh.publish(GeoRepo, "20261024", map[string][]byte{
		"geosite.dat": geosite, "geosite.dat.sha256sum": []byte(sum(geosite) + "  geosite.dat"),
		"geoip.dat": geoip, "geoip.dat.sha256sum": []byte(sum(geoip) + "  geoip.dat"),
	})
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "geosite.dat"), []byte("old site"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	task := Geo{Clients: clients(), AssetDir: assets, WorkDir: r.workDir, Reload: func() error {
		return os.ErrInvalid
	}}
	if _, err := r.Start(task.Run); err != nil {
		t.Fatal(err)
	}
	job := wait(t, r)
	if job.State != pb.UpdateState_UPDATE_STATE_FAILED || !strings.Contains(job.Error, "put back") {
		t.Fatalf("job = %v %q", job.State, job.Error)
	}
	got, err := os.ReadFile(filepath.Join(assets, "geoip.dat"))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty previous geoip wasn't restored: len=%d err=%v", len(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(assets, "geosite.dat")); err != nil || string(got) != "old site" {
		t.Fatalf("geosite = %q (%v)", got, err)
	}
	assertNoGeoArtifacts(t, assets)
}

func TestGeoRefreshHoldsXrayGuardAcrossSwapAndReload(t *testing.T) {
	gh := newFakeGitHub(t)
	geosite, geoip := []byte("new site"), []byte("new ip")
	gh.publish(GeoRepo, "20261024", map[string][]byte{
		"geosite.dat": geosite, "geosite.dat.sha256sum": []byte(sum(geosite) + "  geosite.dat"),
		"geoip.dat": geoip, "geoip.dat.sha256sum": []byte(sum(geoip) + "  geoip.dat"),
	})
	assets := t.TempDir()
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	var guard sync.Mutex
	entered := make(chan struct{})
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	reloadCheck := make(chan error, 1)
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, t.TempDir())
	task := Geo{
		Clients: clients(), AssetDir: assets, WorkDir: r.workDir,
		LockXray: func(fn func() error) error {
			guard.Lock()
			defer guard.Unlock()
			return fn()
		},
		Reload: func() error {
			var checkErr error
			if guard.TryLock() {
				guard.Unlock()
				checkErr = fmt.Errorf("Xray guard was not held during reload")
			} else {
				ip, _ := os.ReadFile(filepath.Join(assets, "geoip.dat"))
				site, _ := os.ReadFile(filepath.Join(assets, "geosite.dat"))
				if string(ip) != "new ip" || string(site) != "new site" {
					checkErr = fmt.Errorf("reload saw mixed active pair: geoip=%q geosite=%q", ip, site)
				}
			}
			reloadCheck <- checkErr
			close(entered)
			<-release
			return checkErr
		},
	}
	if _, err := r.Start(task.Run); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("geo update did not reach reload")
	}
	// A concurrent Xray apply tries the same guard: it must wait until the geo
	// swap and reload have finished.
	applied := make(chan struct{})
	go func() {
		guard.Lock()
		close(applied)
		guard.Unlock()
	}()
	select {
	case <-applied:
		t.Fatal("concurrent apply acquired the Xray guard during geo swap/reload")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	released = true
	job := wait(t, r)
	if err := <-reloadCheck; err != nil {
		t.Fatal(err)
	}
	if job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("job = %v (%s)", job.State, job.Error)
	}
	select {
	case <-applied:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent apply stayed blocked after geo reload finished")
	}
	for name, want := range map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("active %s = %q (%v), want %q", name, got, err, want)
		}
	}
	assertNoGeoArtifacts(t, assets)
}

func TestRecoverGeoRestoresLegacyBackupWhenActiveMissing(t *testing.T) {
	assets := t.TempDir()
	// Legacy unmanaged pair (no metadata) whose active files were renamed to .old
	// before the old updater crashed.
	for name, body := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		if err := os.WriteFile(filepath.Join(assets, name+".old"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecoverGeo(assets); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want old pair restored", name, got, err)
		}
	}
	assertNoGeoArtifacts(t, assets)
}
