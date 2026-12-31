//go:build linux

package service

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContained(t *testing.T) {
	for name, tc := range map[string]struct {
		first, kubernetes   string
		mark, systemd, want bool
	}{
		"a machine that masir doesn't know": {first: "runit"},
		"docker or podman":                  {mark: true, first: "sh", want: true},
		"kubernetes":                        {first: "pause", kubernetes: "10.0.0.1", want: true},
		"masir is the first process":        {first: "masir", want: true},
		"a container that boots systemd":    {mark: true, first: "systemd", systemd: true},
	} {
		t.Run(name, func(t *testing.T) {
			add := machine(t)
			marks, first := containerMarks, firstProcess
			t.Cleanup(func() { containerMarks, firstProcess = marks, first })
			dir := t.TempDir()
			containerMarks, firstProcess = []string{filepath.Join(dir, "mark")}, filepath.Join(dir, "comm")
			t.Setenv("KUBERNETES_SERVICE_HOST", tc.kubernetes)
			files := map[string]string{firstProcess: tc.first + "\n"}
			if tc.mark {
				files[containerMarks[0]] = ""
			}
			for path, text := range files {
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.systemd {
				add("systemd/units")
			}
			if got := Contained(); got != tc.want {
				t.Fatalf("Contained() = %v, want %v", got, tc.want)
			}
		})
	}
}
