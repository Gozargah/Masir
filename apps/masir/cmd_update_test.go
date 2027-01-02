package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type updateCheckDaemon struct {
	pb.DaemonServiceClient
}

func (*updateCheckDaemon) CheckUpdate(context.Context, *pb.CheckUpdateRequest, ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	return &pb.CheckUpdateResponse{Release: &pb.ReleaseInfo{CurrentVersion: "0.1.11", LatestVersion: "v0.1.11"}}, nil
}

func updateOutput(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr; w.Close() }()
	err = fn()
	w.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, readErr := io.ReadAll(r)
	if err != nil || readErr != nil {
		t.Fatalf("command error=%v, read error=%v, output=%s", err, readErr, out)
	}
	return string(out)
}

func TestUpdateWithCurrentDaemon(t *testing.T) {
	oldClient, oldVersion := cachedClient, version
	cachedClient = &updateCheckDaemon{}
	t.Cleanup(func() { cachedClient, version = oldClient, oldVersion })
	// Any installation RPC would panic through the embedded nil client.
	for _, tc := range []struct {
		name, cli, want string
		check, force    bool
	}{
		{"stale check", "0.1.10", "masir update", true, false},
		{"matching CLI", "0.1.11", "is the latest version", false, false},
		{"matching prefixed CLI", "v0.1.11", "is the latest version", false, false},
		{"newer CLI", "0.1.12", "is the latest version", false, false},
		{"development CLI", "dev", "is the latest version", false, false},
		{"forced check", "0.1.10", "Reinstalling", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version = tc.cli
			a := args{flags: map[string][]string{}}
			if tc.check {
				a.flags["check"] = []string{"true"}
			}
			if tc.force {
				a.flags["force"] = []string{"true"}
			}
			out := updateOutput(t, func() error { return cmdUpdate(a) })
			if !strings.Contains(out, tc.want) || (tc.name == "stale check" && !strings.Contains(out, tc.cli)) {
				t.Fatalf("output = %q, want %q", out, tc.want)
			}
		})
	}
}

type releaseDaemon struct {
	jsonCommandDaemon
	release *pb.ReleaseInfo
	err     error
}

func (f *releaseDaemon) CheckUpdate(context.Context, *pb.CheckUpdateRequest, ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	return &pb.CheckUpdateResponse{Release: f.release}, f.err
}

func TestUpdateCheckJSON(t *testing.T) {
	stable, beta := pb.UpdateChannel_UPDATE_CHANNEL_STABLE, pb.UpdateChannel_UPDATE_CHANNEL_BETA
	for _, tc := range []struct {
		name    string
		argv    []string
		release *pb.ReleaseInfo
		err     error
		code    int
		want    string // on stdout, or in the error
	}{
		{"newer", []string{"--check"}, &pb.ReleaseInfo{CurrentVersion: "0.1.11", LatestVersion: "v0.2.0", Available: true, Channel: stable}, nil, 0,
			`{"current":"0.1.11","latest":"0.2.0","available":true,"channel":"stable","cli":"0.1.11"}`},
		// The service was updated and this copy wasn't: nothing is available, and it is still old.
		{"current", []string{"--check", "--channel", "beta"}, &pb.ReleaseInfo{CurrentVersion: "0.2.0", LatestVersion: "v0.2.0", Channel: beta}, nil, 0,
			`{"current":"0.2.0","latest":"0.2.0","available":false,"channel":"beta","cli":"0.1.11"}`},
		{"daemon without channels", []string{"--check"}, &pb.ReleaseInfo{CurrentVersion: "0.1.0", LatestVersion: "v0.2.0", Available: true}, nil, 0,
			`{"current":"0.1.0","latest":"0.2.0","available":true,"channel":"","cli":"0.1.11"}`},
		{"no answer", []string{"--check"}, nil, errors.New("GitHub answered 403"), 1, "GitHub refused the request (403)"},
		{"not a check", nil, nil, nil, 1, "--check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := version
			version = "0.1.11"
			t.Cleanup(func() { version = old })
			f := &releaseDaemon{release: tc.release, err: tc.err}
			out, diagnostic, code := runJSONCommand(t, f, append([]string{"update", "--json"}, tc.argv...)...)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stdout %q, stderr %q", code, tc.code, out, diagnostic)
			}
			if code == 0 {
				if strings.TrimSpace(out) != tc.want || diagnostic != "" {
					t.Fatalf("stdout %q, stderr %q, want %s alone", out, diagnostic, tc.want)
				}
				return
			}
			if out != "" || !json.Valid([]byte(diagnostic)) || !strings.Contains(diagnostic, tc.want) {
				t.Fatalf("stdout %q, stderr %q, want only a JSON error with %q", out, diagnostic, tc.want)
			}
		})
	}
}

func TestSyncSelfFromService(t *testing.T) {
	// A real subprocess verifies the --version invocation and exercises file
	// replacement without touching the test executable or an installed service.
	dir := t.TempDir()
	src := filepath.Join(dir, "service copy")
	if runtime.GOOS == "windows" {
		src += ".exe"
	}
	fixture := filepath.Join(dir, "main.go")
	if err := os.WriteFile(fixture, []byte(`package main
import ("fmt"; "os")
func main() {
 if len(os.Args) != 2 || os.Args[1] != "--version" { os.Exit(2) }
 if service := os.Getenv("MASIR_TEST_REPLACE_SERVICE"); service != "" {
  if os.Rename(service, service+".previous") != nil { os.Exit(3) }
  if os.Rename(os.Getenv("MASIR_TEST_SERVICE_REPLACEMENT"), service) != nil { os.Exit(4) }
 }
 fmt.Print(os.Getenv("MASIR_TEST_VERSION_OUTPUT"))
 if os.Getenv("MASIR_TEST_VERSION_FAIL") == "1" { os.Exit(1) }
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", src, fixture).CombinedOutput(); err != nil {
		t.Fatalf("build version fixture: %v\n%s", err, out)
	}
	oldVersion, oldDir := version, selfUpdateDir
	t.Cleanup(func() { version, selfUpdateDir = oldVersion, oldDir })
	t.Setenv("MASIR_ANALYTICS", "off")
	for _, tc := range []struct {
		name, cli, output, target                                               string
		fail, missing, link, readOnly, swap, missingParent, sibling, wantUpdate bool
	}{
		{name: "older CLI", cli: "0.1.10", output: "masir version 0.1.11\n", wantUpdate: true},
		{name: "v prefix", cli: "v0.1.10", output: "masir version v0.1.11\n", wantUpdate: true},
		{name: "prerelease CLI", cli: "0.1.11-rc.1", output: "masir version 0.1.11\n", wantUpdate: true},
		{name: "CLI symlink", cli: "0.1.10", output: "masir version 0.1.11\n", link: true, wantUpdate: true},
		{name: "permission fallback", cli: "0.1.10", output: "masir version 0.1.11\n", readOnly: true},
		{name: "manual cleanup preserves other files", cli: "0.1.10", output: "masir version 0.1.11\n", readOnly: true, sibling: true},
		{name: "failed replacement cleanup", cli: "0.1.10", output: "masir version 0.1.11\n", missingParent: true},
		{name: "service replaced during probe", cli: "0.1.10", output: "masir version 0.1.11\n", swap: true, wantUpdate: true},
		{name: "service replaced before manual repair", cli: "0.1.10", output: "masir version 0.1.11\n", swap: true, readOnly: true},
		{name: "same CLI version", cli: "0.1.11", output: "masir version 0.1.11\n"},
		{name: "newer CLI", cli: "0.1.12", output: "masir version 0.1.11\n"},
		{name: "development CLI", cli: "dev", output: "masir version 0.1.11\n"},
		{name: "older service", cli: "0.1.10", output: "masir version 0.1.9\n"},
		{name: "service behind daemon", cli: "0.1.9", output: "masir version 0.1.10\n"},
		{name: "service ahead of daemon", cli: "0.1.10", output: "masir version 0.1.12\n"},
		{name: "development service", cli: "0.1.10", output: "masir version dev\n"},
		{name: "malformed output", cli: "0.1.10", output: "another-program version 0.1.11\n"},
		{name: "failed version command", cli: "0.1.10", output: "masir version 0.1.11\n", fail: true},
		{name: "missing service binary", cli: "0.1.10", missing: true},
		{name: "macOS app", cli: "0.1.10", output: "masir version 0.1.11\n", target: "Masir.app/Contents/Resources/bin/masir"},
		{name: "symlink into app", cli: "0.1.10", output: "masir version 0.1.11\n", target: "Masir.app/Contents/Resources/bin/masir", link: true},
		{name: "portable app", cli: "0.1.10", output: "masir version 0.1.11\n", target: "resources/bin/masir"},
		{name: "Linux package", cli: "0.1.10", output: "masir version 0.1.11\n", target: "opt/masir-desktop/bin/masir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.readOnly && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("requires Unix directory permissions and an unprivileged user")
			}
			version = tc.cli
			t.Setenv("MASIR_TEST_REPLACE_SERVICE", "")
			if tc.swap {
				replacement := filepath.Join(t.TempDir(), "rollback")
				if err := os.WriteFile(replacement, []byte("older service binary"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("MASIR_TEST_REPLACE_SERVICE", src)
				t.Setenv("MASIR_TEST_SERVICE_REPLACEMENT", replacement)
				t.Cleanup(func() {
					if _, err := os.Stat(src + ".previous"); err == nil {
						os.Remove(src)
						if err := os.Rename(src+".previous", src); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
			t.Setenv("MASIR_TEST_VERSION_OUTPUT", tc.output)
			stageParent := t.TempDir()
			selfUpdateDir = func() (string, error) { return stageParent, nil }
			t.Setenv("MASIR_TEST_VERSION_FAIL", "0")
			if tc.fail {
				t.Setenv("MASIR_TEST_VERSION_FAIL", "1")
			}
			dst := filepath.Join(t.TempDir(), "masir")
			if tc.target != "" {
				dst = filepath.Join(t.TempDir(), filepath.FromSlash(tc.target))
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			const original = "original CLI"
			if err := os.WriteFile(dst, []byte(original), 0o755); err != nil {
				t.Fatal(err)
			}
			target := dst
			if tc.missingParent {
				target = filepath.Join(t.TempDir(), "missing", "masir")
			}
			if tc.link {
				link := filepath.Join(filepath.Dir(dst), "cli-link")
				if err := os.Symlink(dst, link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				target = link
			}
			if tc.readOnly {
				if err := os.Chmod(filepath.Dir(dst), 0o555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(filepath.Dir(dst), 0o755) })
			}
			candidate := src
			if tc.missing {
				candidate += ".missing"
			}
			wantHash, err := hashFile(src)
			if err != nil {
				t.Fatal(err)
			}
			out := updateOutput(t, func() error { return syncSelfFromService(candidate, target, "0.1.11") })
			if tc.swap {
				if got, err := hashFile(src); err != nil || got == wantHash {
					t.Fatalf("fixture did not replace the service: %v", err)
				}
			}
			if tc.wantUpdate {
				if got, err := hashFile(dst); err != nil || got != wantHash {
					t.Fatalf("CLI did not receive the verified bytes: err=%v, output=%q", err, out)
				}
			} else if got, err := os.ReadFile(dst); err != nil || string(got) != original {
				t.Fatalf("CLI was overwritten: %q, %v", got, err)
			}
			if tc.link {
				if got, err := os.Readlink(target); err != nil || got != dst {
					t.Fatalf("CLI link was replaced: target=%q, err=%v", got, err)
				}
			}
			if tc.readOnly && (!strings.Contains(out, "daemon sync-self") || !strings.Contains(out, "--cleanup-source")) {
				t.Fatalf("missing elevation fallback: %q", out)
			}
			stages, err := os.ReadDir(stageParent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.readOnly {
				_, from, ok := strings.Cut(out, "--from '")
				snapshot, _, closed := strings.Cut(from, "'")
				if !ok || !closed || len(stages) != 1 || !strings.HasPrefix(snapshot, stageParent+string(filepath.Separator)) {
					t.Fatalf("manual command must use the retained snapshot: %q", out)
				}
				if err := os.Chmod(filepath.Dir(dst), 0o755); err != nil {
					t.Fatal(err)
				}
				oldElevated := elevated
				elevated = func() bool { return true }
				t.Cleanup(func() { elevated = oldElevated })
				if tc.sibling {
					if err := os.WriteFile(filepath.Join(filepath.Dir(snapshot), "keep"), []byte("keep"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := daemonSyncSelf(args{flags: map[string][]string{"from": {snapshot}, "to": {dst}, "cleanup-source": {"true"}}}); err != nil {
					t.Fatal(err)
				}
				if got, err := hashFile(dst); err != nil || got != wantHash {
					t.Fatalf("manual repair did not receive verified bytes: %v", err)
				}
				if _, err := os.Stat(snapshot); !os.IsNotExist(err) {
					t.Fatalf("manual repair left its source snapshot: %v", err)
				}
				if tc.sibling {
					if got, err := os.ReadFile(filepath.Join(filepath.Dir(snapshot), "keep")); err != nil || string(got) != "keep" {
						t.Fatalf("manual cleanup removed another file: %q, %v", got, err)
					}
				} else if _, err := os.Stat(filepath.Dir(snapshot)); !os.IsNotExist(err) {
					t.Fatalf("manual repair left an empty snapshot directory: %v", err)
				}
			} else if len(stages) != 0 {
				t.Fatalf("snapshot was not cleaned up: %v", stages)
			}
			if !tc.wantUpdate && !tc.readOnly && !tc.missingParent && tc.target == "" && !strings.Contains(out, "masir update --force") {
				t.Fatalf("missing repair fallback: %q", out)
			}
		})
	}
}

func TestSyncSelfCleanupGuards(t *testing.T) {
	oldElevated := elevated
	elevated = func() bool { return true }
	t.Cleanup(func() { elevated = oldElevated })
	for _, tc := range []struct {
		name, source       string
		cleanup, wantError bool
	}{
		{"snapshot", "snapshot", true, false},
		{"ordinary source", "ordinary", true, true},
		{"legacy command preserves source", "ordinary", false, false},
		{"source is destination", "same", true, true},
		{"linked source", "file-link", true, true},
		{"linked staging directory", "dir-link", true, true},
		{"failed replacement preserves source", "missing-target", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stage := filepath.Join(dir, ".cli-update-test")
			if err := os.Mkdir(stage, 0o700); err != nil {
				t.Fatal(err)
			}
			src, dst := filepath.Join(stage, "masir"), filepath.Join(dir, "target")
			if tc.source == "ordinary" {
				src = filepath.Join(dir, "masir")
			}
			if err := os.WriteFile(src, []byte("new CLI"), 0o500); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, []byte("old CLI"), 0o755); err != nil {
				t.Fatal(err)
			}
			switch tc.source {
			case "same":
				dst = src
			case "file-link", "dir-link":
				oldPath, newPath := src, filepath.Join(dir, "original")
				if tc.source == "dir-link" {
					oldPath = stage
				}
				if err := os.Rename(oldPath, newPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(newPath, oldPath); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "missing-target":
				dst = filepath.Join(dir, "missing", "masir")
			}
			before, _ := os.ReadFile(dst)
			argv := syncSelfArgs(src, dst, tc.cleanup)
			cmd, _, err := rootCmd().Find(argv[:2])
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.ParseFlags(argv[2:]); err != nil {
				t.Fatal(err)
			}
			err = daemonSyncSelf(argsFrom(cmd, nil))
			if (err != nil) != tc.wantError {
				t.Fatalf("sync-self error = %v, want error=%v", err, tc.wantError)
			}
			if tc.wantError {
				if got, _ := os.ReadFile(dst); string(got) != string(before) {
					t.Fatalf("refused command changed the destination: %q", got)
				}
			}
			if !tc.cleanup || tc.wantError {
				if got, err := os.ReadFile(src); err != nil || string(got) != "new CLI" {
					t.Fatalf("source was removed or changed: %q, %v", got, err)
				}
			} else if _, err := os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("successful cleanup left the snapshot directory: %v", err)
			}
		})
	}
}

func TestFriendlyUpdateError(t *testing.T) {
	for raw, want := range map[string]string{
		"install /usr/local/bin/masir: open /usr/local/bin/masir.new: permission denied": "permission",
		"install /x: read-only file system":                                              "read-only",
		"install /x: no space left on device":                                            "disk is full",
		"install /x: text file busy":                                                     "in use",
		"The download stopped. Try again.":                                               "download stopped. try again. what arrived is kept",
		"something else":                                                                 "couldn't install the update",
	} {
		headline, adv := friendlyUpdateError(raw)
		if got := headline + " " + adv.plain(); !strings.Contains(strings.ToLower(got), want) {
			t.Errorf("friendlyUpdateError(%q) = %q; missing %q", raw, got, want)
		}
	}
}

func TestSyncSelfCommandIsCopyable(t *testing.T) {
	src, dst := "/tmp/new masir/masir", "/usr/local/bin/masir"
	got := syncSelfCommand(src, dst)
	if runtime.GOOS == "windows" {
		if strings.Contains(got, "sudo") || !strings.Contains(got, `"`+dst+`"`) {
			t.Fatalf("windows command = %q", got)
		}
		return
	}
	for _, want := range []string{"sudo ", dst, "daemon sync-self", "--from", src, "--to"} {
		if !strings.Contains(got, want) {
			t.Errorf("command = %q; missing %q", got, want)
		}
	}
	if strings.Contains(got, "cp ") {
		t.Errorf("command should not use cp: %q", got)
	}
}

func TestWritableDir(t *testing.T) {
	if !writableDir(t.TempDir()) {
		t.Fatal("a temp dir should be writable")
	}
	if runtime.GOOS == "windows" {
		return
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	if writableDir(filepath.Clean(dir)) {
		t.Fatal("a read-only dir should not be writable")
	}
}

type channelUpdateDaemon struct {
	pb.DaemonServiceClient
	release          *pb.ReleaseInfo
	settingsResponse *pb.Settings
	checkReqs        []*pb.CheckUpdateRequest
	startReqs        []*pb.StartUpdateRequest
	updateSettings   int
}

func (d *channelUpdateDaemon) CheckUpdate(_ context.Context, req *pb.CheckUpdateRequest, _ ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	d.checkReqs = append(d.checkReqs, req)
	return &pb.CheckUpdateResponse{Release: d.release}, nil
}

func (d *channelUpdateDaemon) StartUpdate(_ context.Context, req *pb.StartUpdateRequest, _ ...grpc.CallOption) (*pb.StartUpdateResponse, error) {
	d.startReqs = append(d.startReqs, req)
	return &pb.StartUpdateResponse{Job: &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_UP_TO_DATE, Version: d.release.GetLatestVersion()}}, nil
}

func (d *channelUpdateDaemon) WatchUpdate(context.Context, *pb.WatchUpdateRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pb.WatchUpdateResponse], error) {
	return &upToDateWatchStream{version: d.release.GetLatestVersion()}, nil
}

func (d *channelUpdateDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{Settings: d.settingsResponse}}, nil
}

func (d *channelUpdateDaemon) UpdateSettings(context.Context, *pb.UpdateSettingsRequest, ...grpc.CallOption) (*pb.UpdateSettingsResponse, error) {
	d.updateSettings++
	return &pb.UpdateSettingsResponse{Settings: d.settingsResponse}, nil
}

type upToDateWatchStream struct {
	version string
	sent    bool
}

func (s *upToDateWatchStream) Recv() (*pb.WatchUpdateResponse, error) {
	if s.sent {
		return nil, io.EOF
	}
	s.sent = true
	return &pb.WatchUpdateResponse{Job: &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_UP_TO_DATE, Version: s.version}}, nil
}
func (s *upToDateWatchStream) Header() (metadata.MD, error) { return nil, nil }
func (s *upToDateWatchStream) Trailer() metadata.MD         { return nil }
func (s *upToDateWatchStream) CloseSend() error             { return nil }
func (s *upToDateWatchStream) Context() context.Context     { return context.Background() }
func (s *upToDateWatchStream) SendMsg(any) error            { return nil }
func (s *upToDateWatchStream) RecvMsg(any) error            { return nil }

func TestUpdateChannelFlagIsOneShotAndPropagated(t *testing.T) {
	oldClient, oldVersion := cachedClient, version
	t.Cleanup(func() { cachedClient, version = oldClient, oldVersion })
	version = "0.1.14"

	t.Run("check beta does not persist settings", func(t *testing.T) {
		d := &channelUpdateDaemon{
			release: &pb.ReleaseInfo{
				CurrentVersion: "0.1.14",
				LatestVersion:  "v0.1.15-beta.1",
				Available:      true,
				Channel:        pb.UpdateChannel_UPDATE_CHANNEL_BETA,
			},
		}
		cachedClient = d
		out := updateOutput(t, func() error {
			return cmdUpdate(args{flags: map[string][]string{"check": {"true"}, "channel": {"beta"}}})
		})
		if !strings.Contains(out, "v0.1.15-beta.1") {
			t.Fatalf("output = %q, want beta version", out)
		}
		if len(d.checkReqs) != 1 || d.checkReqs[0].GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_BETA || !d.checkReqs[0].GetForce() {
			t.Fatalf("checkReqs = %+v", d.checkReqs)
		}
		if len(d.startReqs) != 0 || d.updateSettings != 0 {
			t.Fatalf("startReqs=%d updateSettings=%d", len(d.startReqs), d.updateSettings)
		}
	})

	t.Run("install beta sends channel to StartUpdate without persisting settings", func(t *testing.T) {
		d := &channelUpdateDaemon{
			release: &pb.ReleaseInfo{
				CurrentVersion: "0.1.14",
				LatestVersion:  "v0.1.15-beta.1",
				Available:      true,
				Channel:        pb.UpdateChannel_UPDATE_CHANNEL_BETA,
			},
		}
		cachedClient = d
		_ = updateOutput(t, func() error {
			return cmdUpdate(args{flags: map[string][]string{"yes": {"true"}, "channel": {"beta"}}})
		})
		if len(d.checkReqs) != 1 || d.checkReqs[0].GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_BETA {
			t.Fatalf("checkReqs = %+v", d.checkReqs)
		}
		if len(d.startReqs) != 1 || d.startReqs[0].GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_BETA {
			t.Fatalf("startReqs = %+v", d.startReqs)
		}
		if d.updateSettings != 0 {
			t.Fatalf("updateSettings = %d, want 0 (one-shot)", d.updateSettings)
		}
	})

	t.Run("warns when older daemon ignores channel", func(t *testing.T) {
		d := &channelUpdateDaemon{
			release: &pb.ReleaseInfo{
				CurrentVersion: "0.1.14",
				LatestVersion:  "v0.1.14",
				Available:      false,
			},
		}
		cachedClient = d
		out := updateOutput(t, func() error {
			return cmdUpdate(args{flags: map[string][]string{"check": {"true"}, "channel": {"beta"}}})
		})
		if !strings.Contains(out, "predates update channels") {
			t.Fatalf("output = %q, want old-daemon warning", out)
		}
	})

	t.Run("rejects invalid channel", func(t *testing.T) {
		d := &channelUpdateDaemon{}
		cachedClient = d
		err := cmdUpdate(args{flags: map[string][]string{"channel": {"nightly"}}})
		if err == nil || len(d.checkReqs) != 0 {
			t.Fatalf("err=%v checkReqs=%d", err, len(d.checkReqs))
		}
	})

	t.Run("install without --channel retains checked channel", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			checked pb.UpdateChannel
			want    pb.UpdateChannel
		}{
			{"retains stable", pb.UpdateChannel_UPDATE_CHANNEL_STABLE, pb.UpdateChannel_UPDATE_CHANNEL_STABLE},
			{"retains beta", pb.UpdateChannel_UPDATE_CHANNEL_BETA, pb.UpdateChannel_UPDATE_CHANNEL_BETA},
			{"falls back to unspecified on older daemon", pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED, pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := &channelUpdateDaemon{
					release: &pb.ReleaseInfo{
						CurrentVersion: "0.1.14",
						LatestVersion:  "v0.1.15",
						Available:      true,
						Channel:        tc.checked,
					},
				}
				cachedClient = d
				_ = updateOutput(t, func() error {
					return cmdUpdate(args{flags: map[string][]string{"yes": {"true"}}})
				})
				if len(d.startReqs) != 1 || d.startReqs[0].GetChannel() != tc.want {
					t.Fatalf("startReqs = %+v, want channel %v", d.startReqs, tc.want)
				}
			})
		}
	})
}

func TestUpdateChannelApplySettingVerifiesDaemonResponse(t *testing.T) {
	oldClient := cachedClient
	t.Cleanup(func() { cachedClient = oldClient })
	s, err := findSetting("updateChannel")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("accepts daemon that persists channel", func(t *testing.T) {
		d := &channelUpdateDaemon{
			settingsResponse: &pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA},
		}
		cachedClient = d
		out := updateOutput(t, func() error {
			return applySetting(s, "beta")
		})
		if d.updateSettings != 1 || !strings.Contains(out, "beta") {
			t.Fatalf("updateSettings=%d out=%q", d.updateSettings, out)
		}
	})

	t.Run("fails when older daemon leaves channel unspecified", func(t *testing.T) {
		d := &channelUpdateDaemon{
			settingsResponse: &pb.Settings{},
		}
		cachedClient = d
		err := applySetting(s, "beta")
		if err == nil || !strings.Contains(err.Error(), "predates update channels") {
			t.Fatalf("err = %v, want legacy-daemon error", err)
		}
	})
}

func captureCommandOutput(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	runErr := fn()
	w.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	out, readErr := io.ReadAll(r)
	r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out), runErr
}

type stepWatchStream struct {
	jobs []*pb.UpdateJob
}

func (s *stepWatchStream) Recv() (*pb.WatchUpdateResponse, error) {
	if len(s.jobs) == 0 {
		return nil, io.EOF
	}
	j := s.jobs[0]
	s.jobs = s.jobs[1:]
	return &pb.WatchUpdateResponse{Job: j}, nil
}
func (s *stepWatchStream) Header() (metadata.MD, error) { return nil, nil }
func (s *stepWatchStream) Trailer() metadata.MD         { return nil }
func (s *stepWatchStream) CloseSend() error             { return nil }
func (s *stepWatchStream) Context() context.Context     { return context.Background() }
func (s *stepWatchStream) SendMsg(any) error            { return nil }
func (s *stepWatchStream) RecvMsg(any) error            { return nil }

func TestFollowUpdateStreamEOFBeforeTerminalStateFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial *pb.UpdateJob
		jobs    []*pb.UpdateJob
		wantErr bool
	}{
		{"downloading then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_DOWNLOADING, BytesDone: 10, BytesTotal: 100}}, true},
		{"initial checking then EOF", &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_CHECKING}, nil, true},
		{"verifying then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_VERIFYING}}, true},
		{"installing then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_INSTALLING, Version: "0.2.0"}}, true},
		{"unspecified then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_UNSPECIFIED}}, true},
		{"done then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_DONE, Version: "0.2.0"}}, false},
		{"stopped then EOF", nil, []*pb.UpdateJob{{State: pb.UpdateState_UPDATE_STATE_STOPPED}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := captureCommandOutput(t, func() error {
				return followUpdateStream(pb.UpdateTarget_UPDATE_TARGET_MASIR, &stepWatchStream{jobs: tc.jobs}, tc.initial)
			})
			if tc.wantErr {
				if !errors.Is(err, errReported) {
					t.Fatalf("err = %v, want errReported", err)
				}
				if strings.Contains(out, "Update finished.") {
					t.Fatalf("mid-job EOF reported success: %q", out)
				}
				if strings.Contains(out, "Update installed.") {
					t.Fatalf("mid-job EOF reported installed: %q", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("terminal job returned %v, output %q", err, out)
			}
		})
	}
}

type staticWatchDaemon struct {
	pb.DaemonServiceClient
	stream pb.DaemonService_WatchUpdateClient
}

func (d *staticWatchDaemon) WatchUpdate(context.Context, *pb.WatchUpdateRequest, ...grpc.CallOption) (pb.DaemonService_WatchUpdateClient, error) {
	return d.stream, nil
}

func TestWatchStatusTargetInitialEOFIsAClearError(t *testing.T) {
	oldClient := cachedClient
	cachedClient = &staticWatchDaemon{stream: &stepWatchStream{}}
	t.Cleanup(func() { cachedClient = oldClient })

	out, err := captureCommandOutput(t, func() error {
		return watchStatusTarget(pb.UpdateTarget_UPDATE_TARGET_MASIR)
	})
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, output %q; want a clear non-EOF error", err, out)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "daemon") {
		t.Fatalf("err = %q, want it to name the daemon", err)
	}
}

type versionStatusDaemon struct {
	pb.DaemonServiceClient
	getStatus func() (*pb.GetStatusResponse, error)
}

func (d *versionStatusDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return d.getStatus()
}

func testStatusVersion(version string) func() (*pb.GetStatusResponse, error) {
	return func() (*pb.GetStatusResponse, error) {
		return &pb.GetStatusResponse{Status: &pb.Status{Version: version}}, nil
	}
}

func withAwaitSeams(t *testing.T, running func() (pb.DaemonServiceClient, bool), start func() (pb.DaemonServiceClient, error)) {
	t.Helper()
	oldRun, oldStart := awaitRunningDaemon, awaitStartDaemon
	oldTimeout, oldPoll, oldWait := awaitDaemonTimeout, awaitDaemonPoll, awaitStartedWait
	oldClient, oldFromDial := cachedClient, cachedClientFromDial
	t.Cleanup(func() {
		awaitRunningDaemon, awaitStartDaemon = oldRun, oldStart
		awaitDaemonTimeout, awaitDaemonPoll, awaitStartedWait = oldTimeout, oldPoll, oldWait
		cachedClient, cachedClientFromDial = oldClient, oldFromDial
	})
	awaitRunningDaemon, awaitStartDaemon = running, start
	awaitDaemonTimeout, awaitDaemonPoll, awaitStartedWait = 30*time.Millisecond, 2*time.Millisecond, 300*time.Millisecond
}

func TestAwaitDaemonTimeoutRejectsOldVersion(t *testing.T) {
	old := &versionStatusDaemon{getStatus: testStatusVersion("0.1.10")}
	started := false
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return old, true },
		func() (pb.DaemonServiceClient, error) { started = true; return old, nil },
	)
	err := awaitDaemon("0.2.0")
	if err == nil || !strings.Contains(err.Error(), "0.1.10") || !strings.Contains(err.Error(), "0.2.0") {
		t.Fatalf("err = %v, want an old-version mismatch naming both versions", err)
	}
	if started {
		t.Fatal("started a fallback daemon although the old one answered")
	}
}

func TestAwaitDaemonTimeoutAcceptsMatchingVersion(t *testing.T) {
	matching := &versionStatusDaemon{getStatus: testStatusVersion("0.2.0")}
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return matching, true },
		func() (pb.DaemonServiceClient, error) {
			t.Fatal("started a daemon although one answered")
			return nil, nil
		},
	)
	if err := awaitDaemon("v0.2.0"); err != nil {
		t.Fatalf("awaitDaemon = %v", err)
	}
}

func TestAwaitDaemonFallbackDiscardsStaleCachedClient(t *testing.T) {
	oldEnsure, oldDial := daemonEnsure, daemonDial
	oldClient, oldFromDial := cachedClient, cachedClientFromDial
	t.Cleanup(func() {
		daemonEnsure, daemonDial = oldEnsure, oldDial
		cachedClient, cachedClientFromDial = oldClient, oldFromDial
	})
	stale := &versionStatusDaemon{getStatus: testStatusVersion("0.1.10")}
	fresh := &versionStatusDaemon{getStatus: testStatusVersion("0.2.0")}
	ensureCalls := 0
	daemonEnsure = func(bool) error {
		ensureCalls++
		return nil
	}
	daemonDial = func() (pb.DaemonServiceClient, error) {
		cachedClient = fresh
		cachedClientFromDial = true
		return fresh, nil
	}
	cachedClient, cachedClientFromDial = nil, false
	seenOld := false
	// The old daemon answers during the wait, caching its client through dial().
	// It exits before the timeout; the fallback must not reuse that cached client.
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) {
			if !seenOld {
				seenOld = true
				cachedClient = stale
				cachedClientFromDial = true
				return stale, true
			}
			return nil, false
		},
		daemon, // exercise the real cached-client fallback path
	)
	if err := awaitDaemon("v0.2.0"); err != nil {
		t.Fatalf("awaitDaemon = %v", err)
	}
	if ensureCalls != 1 {
		t.Fatalf("ensureDaemon calls = %d, want the fallback daemon started once", ensureCalls)
	}
	if cachedClient != fresh {
		t.Fatalf("cachedClient = %v, want the freshly dialed daemon", cachedClient)
	}
}

func TestDaemonIgnoresStaleDialedClient(t *testing.T) {
	oldAlive, oldEnsure, oldDial := daemonAliveFn, daemonEnsure, daemonDial
	oldClient, oldFromDial := cachedClient, cachedClientFromDial
	t.Cleanup(func() {
		daemonAliveFn, daemonEnsure, daemonDial = oldAlive, oldEnsure, oldDial
		cachedClient, cachedClientFromDial = oldClient, oldFromDial
	})
	stale := &versionStatusDaemon{getStatus: testStatusVersion("0.1.10")}
	fresh := &versionStatusDaemon{getStatus: testStatusVersion("0.2.0")}
	cachedClient, cachedClientFromDial = stale, true
	daemonAliveFn = func() bool { return false }
	ensured, dialed := 0, 0
	daemonEnsure = func(bool) error { ensured++; return nil }
	daemonDial = func() (pb.DaemonServiceClient, error) {
		dialed++
		cachedClient = fresh
		cachedClientFromDial = true
		return fresh, nil
	}
	got, err := daemon()
	if err != nil {
		t.Fatalf("daemon() = %v", err)
	}
	if got != fresh || ensured != 1 || dialed != 1 {
		t.Fatalf("got=%v ensured=%d dialed=%d, want fresh client after discard", got, ensured, dialed)
	}
}

func TestAwaitDaemonStartsFallbackAndChecksVersion(t *testing.T) {
	fresh := &versionStatusDaemon{getStatus: testStatusVersion("0.2.0")}
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return nil, false },
		func() (pb.DaemonServiceClient, error) { return fresh, nil },
	)
	if err := awaitDaemon("0.2.0"); err != nil {
		t.Fatalf("awaitDaemon = %v", err)
	}

	retried := false
	late := &versionStatusDaemon{getStatus: func() (*pb.GetStatusResponse, error) {
		if !retried {
			retried = true
			return nil, errors.New("starting")
		}
		return testStatusVersion("0.2.0")()
	}}
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return nil, false },
		func() (pb.DaemonServiceClient, error) { return late, nil },
	)
	if err := awaitDaemon("0.2.0"); err != nil {
		t.Fatalf("awaitDaemon waiting for fallback = %v", err)
	}

	wrong := &versionStatusDaemon{getStatus: testStatusVersion("0.1.10")}
	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return nil, false },
		func() (pb.DaemonServiceClient, error) { return wrong, nil },
	)
	if err := awaitDaemon("0.2.0"); err == nil || !strings.Contains(err.Error(), "0.1.10") {
		t.Fatalf("awaitDaemon wrong fallback version = %v", err)
	}

	withAwaitSeams(t,
		func() (pb.DaemonServiceClient, bool) { return nil, false },
		func() (pb.DaemonServiceClient, error) { return nil, errors.New("cannot start") },
	)
	if err := awaitDaemon("0.2.0"); err == nil || !strings.Contains(err.Error(), "didn't come back") {
		t.Fatalf("awaitDaemon start error = %v", err)
	}
}

func TestReplaceSelfWindowsRestoresDestinationWhenSecondRenameFails(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new")
	dst := filepath.Join(dir, "masir.exe")
	if err := os.WriteFile(src, []byte("new binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := 0
	rename := func(from, to string) error {
		calls++
		if calls == 2 {
			return errors.New("simulated rename failure")
		}
		return os.Rename(from, to)
	}
	if err := replaceSelfFor("windows", src, dst, rename); err == nil {
		t.Fatal("replaceSelfFor succeeded despite the failing rename")
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "old binary" {
		t.Fatalf("destination = %q, %v; want the old binary restored", got, err)
	}
	for _, leftover := range []string{dst + ".new", dst + ".old"} {
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Fatalf("leftover %s: %v", leftover, err)
		}
	}
}

func TestUpdateChannelSettingHelpers(t *testing.T) {
	s, err := findSetting("channel")
	if err != nil || s.key != "updateChannel" {
		t.Fatalf("findSetting(channel) = %+v, %v", s, err)
	}
	for _, alias := range []string{"updateChannel", "update-channel", "updates", "prerelease", "beta"} {
		if got, err := findSetting(alias); err != nil || got.key != "updateChannel" {
			t.Fatalf("findSetting(%q) = %+v, %v", alias, got, err)
		}
	}
	v, err := normValue(s, " BETA ")
	if err != nil || v != "beta" {
		t.Fatalf("normValue = %q, %v", v, err)
	}
	if _, err := normValue(s, "nightly"); err == nil {
		t.Fatal("accepted invalid channel nightly")
	}
	req := &pb.UpdateSettingsRequest{}
	s.apply(req, "beta")
	if req.UpdateChannel == nil || *req.UpdateChannel != pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		t.Fatalf("apply(beta) = %+v", req.UpdateChannel)
	}
	if got := s.get(&pb.Settings{}); got != "stable" {
		t.Fatalf("default get = %q, want stable", got)
	}
	if got := s.get(&pb.Settings{UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA}); got != "beta" {
		t.Fatalf("beta get = %q, want beta", got)
	}
}

func TestAServiceDefinitionThatWasNotUpdatedSaysWhyOnlyIfItKnows(t *testing.T) {
	installed, path, reconcile := serviceIsInstalled, serviceBinaryPath, reconcileServiceUnitFn
	t.Cleanup(func() { serviceIsInstalled, serviceBinaryPath, reconcileServiceUnitFn = installed, path, reconcile })
	serviceIsInstalled = func() bool { return true }
	serviceBinaryPath = func() string { return filepath.Join(t.TempDir(), "none") }
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errReported, "warning: The service definition wasn't updated.\n"}, // sudo said why
		{errors.New("the disk is full"), "warning: The service definition wasn't updated: the disk is full\n"},
	} {
		reconcileServiceUnitFn = func() error { return tc.err }
		out, err := captureCommandOutput(t, func() error { return syncServiceBinary(&pb.UpdateJob{StagedDir: t.TempDir()}) })
		if err != nil || !strings.HasPrefix(out, tc.want) || !strings.Contains(out, "masir daemon enable") {
			t.Errorf("%v: %v\n%s", tc.err, err, out)
		}
	}
}

// silentCheckDaemon never answers an update check, as one without a limit of its own may.
type silentCheckDaemon struct{ pb.DaemonServiceClient }

func (silentCheckDaemon) CheckUpdate(ctx context.Context, _ *pb.CheckUpdateRequest, _ ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

type timedOutCheckDaemon struct{ pb.DaemonServiceClient }

func (timedOutCheckDaemon) CheckUpdate(context.Context, *pb.CheckUpdateRequest, ...grpc.CallOption) (*pb.CheckUpdateResponse, error) {
	return nil, status.Error(codes.Unknown, failure.CheckTimedOut)
}

func TestUpdateCheckWithoutAnAnswerEnds(t *testing.T) {
	oldClient, oldWait := cachedClient, updateCheckWait
	t.Cleanup(func() { cachedClient, updateCheckWait = oldClient, oldWait })
	updateCheckWait = 50 * time.Millisecond
	for name, d := range map[string]pb.DaemonServiceClient{"silent": silentCheckDaemon{}, "its own limit": timedOutCheckDaemon{}} {
		t.Run(name, func(t *testing.T) {
			cachedClient = d
			type result struct {
				out string
				err error
			}
			done := make(chan result, 1)
			go func() {
				out, err := captureCommandOutput(t, func() error {
					return cmdUpdate(args{flags: map[string][]string{"check": {"true"}}})
				})
				done <- result{out, err}
			}()
			select {
			case r := <-done:
				if !errors.Is(r.err, errReported) || !strings.Contains(r.out, "Couldn't check for updates. Try again later.") {
					t.Fatalf("err = %v, output %q", r.err, r.out)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting for a daemon that doesn't answer")
			}
		})
	}
}
