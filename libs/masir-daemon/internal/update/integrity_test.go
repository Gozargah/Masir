package update

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A staged binary that changes after verification must not be executed by preflight or
// installed, even if the archive that originally supplied it was signed.
func TestMasirUpdateRejectsStagedBinaryChangedDuringPreflight(t *testing.T) {
	gh := newFakeGitHub(t)
	name := ArchiveName("v0.2.0", runtime.GOOS, runtime.GOARCH)
	arc := archive(t, name, map[string]string{exe("masir"): "new masir", "geosite.dat": "x"})
	gh.publish(ReleaseRepo, "v0.2.0", map[string][]byte{
		name: arc, "checksums.txt": []byte(sum(arc) + "  " + name + "\n"),
	})
	bin := filepath.Join(t.TempDir(), exe("masir"))
	if err := os.WriteFile(bin, []byte("old masir"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, t.TempDir())
	task := Masir{
		Clients: clients(), Current: "0.1.0", Binary: bin, WorkDir: r.workDir,
		Preflight: func(_ context.Context, staged string) error {
			return os.WriteFile(staged, []byte("attacker binary"), 0o755)
		},
	}
	if _, err := r.Start(task.Run); err != nil {
		t.Fatal(err)
	}
	job := wait(t, r)
	if job.State != pb.UpdateState_UPDATE_STATE_FAILED || !strings.Contains(job.Error, "staged") || !strings.Contains(job.Error, "changed after it was verified") {
		t.Fatalf("job = %v %q", job.State, job.Error)
	}
	if got, _ := os.ReadFile(bin); string(got) != "old masir" {
		t.Fatalf("binary = %q, want old binary", got)
	}
}
