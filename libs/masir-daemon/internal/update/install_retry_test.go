package update

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func writePair(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runInstall(t *testing.T, m Masir, staged string) *pb.UpdateJob {
	t.Helper()
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	if _, err := r.Start(func(ctx context.Context, rep *Reporter) error {
		return m.Install(ctx, rep, staged)
	}); err != nil {
		t.Fatal(err)
	}
	return wait(t, r)
}

func TestRetryAfterGeoCommitPreservesRollbackGeo(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	oldMeta, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName))
	if err != nil {
		t.Fatal(err)
	}
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, exe("masir")), []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after installReleaseGeo finished, before installBinaries.
	if _, err := installReleaseGeo(staged, assets); err != nil {
		t.Fatal(err)
	}
	job := runInstall(t, Masir{Binary: bin, AssetDir: assets}, staged)
	if job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry job = %v (%s)", job.State, job.Error)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active geo provenance = %v, %v", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site", geopack.InstalledName: string(oldMeta)} {
		got, err := os.ReadFile(filepath.Join(assets, name+".previous"))
		if err != nil || string(got) != want {
			t.Fatalf("rollback %s = %q (%v), want %q", name, got, err, want)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(assets, "geoip.dat")); string(got) != "new ip" {
		t.Fatalf("active geoip = %q", got)
	}
	if got, _ := os.ReadFile(bin + ".previous"); string(got) != "old binary" {
		t.Fatalf("rollback binary = %q", got)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new binary" {
		t.Fatalf("active binary = %q", got)
	}
}

func TestRetryMidGeoRepairsProvenanceAndPreservesRollback(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	oldMeta, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName))
	if err != nil {
		t.Fatal(err)
	}
	// The first attempt backed up the old pair, then copied the new geo files, and
	// crashed before replacing installed-geo.json.
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		data, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(assets, name+".previous"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(assets, geopack.InstalledName+".previous"), oldMeta, 0o644); err != nil {
		t.Fatal(err)
	}
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, exe("masir")), []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	writePair(t, assets, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	// active installed-geo.json is still old here.
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	job := runInstall(t, Masir{Binary: bin, AssetDir: assets}, staged)
	if job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry job = %v (%s)", job.State, job.Error)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active geo provenance was not repaired: %v, %v", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		got, err := os.ReadFile(filepath.Join(assets, name+".previous"))
		if err != nil || string(got) != want {
			t.Fatalf("rollback %s = %q (%v), want %q", name, got, err, want)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(assets, geopack.InstalledName+".previous")); string(got) != string(oldMeta) {
		t.Fatalf("rollback provenance = %s", got)
	}
	if got, _ := os.ReadFile(bin + ".previous"); string(got) != "old binary" {
		t.Fatalf("rollback binary = %q", got)
	}
}

func TestRetryAfterPartialGeoCompletesReleaseAndPreservesRollback(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	old := map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"}
	writePair(t, assets, old)
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	oldMeta, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName))
	if err != nil {
		t.Fatal(err)
	}
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, exe("masir")), []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after the first attempt saved the old active pair as the
	// rollback pair and replaced geoip.dat, before replacing geosite.dat/metadata.
	writePair(t, assets, old)
	for name, body := range old {
		if err := os.WriteFile(filepath.Join(assets, name+".previous"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(assets, geopack.InstalledName+".previous"), oldMeta, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat"), []byte("new ip"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	job := runInstall(t, Masir{Binary: bin, AssetDir: assets}, staged)
	if job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry job = %v (%s)", job.State, job.Error)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active geo provenance = %v, %v; want managed", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("active %s = %q (%v), want %q (no mixed pair)", name, got, err, want)
		}
	}
	for name, want := range old {
		got, err := os.ReadFile(filepath.Join(assets, name+".previous"))
		if err != nil || string(got) != want {
			t.Fatalf("rollback %s = %q (%v), want original old pair %q", name, got, err, want)
		}
	}
	if got, err := os.ReadFile(filepath.Join(assets, geopack.InstalledName+".previous")); err != nil || string(got) != string(oldMeta) {
		t.Fatalf("rollback provenance = %s (%v), want old metadata", got, err)
	}
	if got, _ := os.ReadFile(bin); string(got) != "new binary" {
		t.Fatalf("active binary = %q", got)
	}
	if got, _ := os.ReadFile(bin + ".previous"); string(got) != "old binary" {
		t.Fatalf("rollback binary = %q", got)
	}
}

func TestRetryFirstInstallAfterPartialGeoCompletesRelease(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, exe("masir")), []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	// First managed install crashed after replacing geoip.dat, before geosite.dat
	// and installed-geo.json existed.
	if err := os.WriteFile(filepath.Join(assets, "geoip.dat"), []byte("new ip"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	job := runInstall(t, Masir{Binary: bin, AssetDir: assets}, staged)
	if job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry job = %v (%s)", job.State, job.Error)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active geo provenance = %v, %v; want managed", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"} {
		got, err := os.ReadFile(filepath.Join(assets, name))
		if err != nil || string(got) != want {
			t.Fatalf("active %s = %q (%v), want %q", name, got, err, want)
		}
	}
}

func TestRetryAfterFullInstallPreservesAllRollbackCopies(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, exe("masir")), []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, exe("masir"))
	svc := filepath.Join(t.TempDir(), exe("masir"))
	client := filepath.Join(t.TempDir(), exe("masir"))
	for _, path := range []string{bin, svc, client} {
		if err := os.WriteFile(path, []byte("old binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := Masir{Binary: bin, ServiceBinary: svc, ClientBinary: client, Privileged: true, AssetDir: assets}
	if job := runInstall(t, m, staged); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("first install = %v (%s)", job.State, job.Error)
	}
	if job := runInstall(t, m, staged); job.State != pb.UpdateState_UPDATE_STATE_DONE {
		t.Fatalf("retry install = %v (%s)", job.State, job.Error)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("active geo provenance = %v, %v", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"} {
		got, err := os.ReadFile(filepath.Join(assets, name+".previous"))
		if err != nil || string(got) != want {
			t.Fatalf("rollback %s = %q (%v), want %q", name, got, err, want)
		}
	}
	for _, path := range []string{bin, svc, client} {
		if got, _ := os.ReadFile(path); string(got) != "new binary" {
			t.Fatalf("active %s = %q", path, got)
		}
		if got, _ := os.ReadFile(path + ".previous"); string(got) != "old binary" {
			t.Fatalf("rollback %s = %q", path, got)
		}
	}
}

func TestInstallReleaseGeoRepairsMetadataWithoutReplacingRollback(t *testing.T) {
	assets, staged := t.TempDir(), t.TempDir()
	writePair(t, assets, map[string]string{"geoip.dat": "old ip", "geosite.dat": "old site"})
	if err := geopack.Record(assets); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"geoip.dat": "older ip", "geosite.dat": "older site"} {
		if err := os.WriteFile(filepath.Join(assets, name+".previous"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePair(t, staged, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if err := geopack.Record(staged); err != nil {
		t.Fatal(err)
	}
	// active geo already matches the release, but provenance still names the old pair.
	writePair(t, assets, map[string]string{"geoip.dat": "new ip", "geosite.dat": "new site"})
	if managed, err := geopack.Managed(assets); err != nil || managed {
		t.Fatalf("setup: Managed = %v, %v; want false", managed, err)
	}
	if _, err := installReleaseGeo(staged, assets); err != nil {
		t.Fatal(err)
	}
	if managed, err := geopack.Managed(assets); err != nil || !managed {
		t.Fatalf("provenance not repaired: %v, %v", managed, err)
	}
	for name, want := range map[string]string{"geoip.dat": "older ip", "geosite.dat": "older site"} {
		got, err := os.ReadFile(filepath.Join(assets, name+".previous"))
		if err != nil || string(got) != want {
			t.Fatalf("rollback %s = %q (%v), want %q preserved", name, got, err, want)
		}
	}
}
