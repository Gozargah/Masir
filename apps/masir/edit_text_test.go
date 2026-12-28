//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ownServerDaemon has one server of the person's own, and refuses JSON it can't read.
type ownServerDaemon struct {
	pb.DaemonServiceClient
	saved []string
}

func (f *ownServerDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: []*pb.Subscription{{Id: "own", Local: true, Configs: []*pb.SubscriptionConfig{{Id: "c1", Name: "Home"}}}}}, nil
}

func (f *ownServerDaemon) GetSubscriptionConfigJSON(context.Context, *pb.GetSubscriptionConfigJSONRequest, ...grpc.CallOption) (*pb.GetSubscriptionConfigJSONResponse, error) {
	return &pb.GetSubscriptionConfigJSONResponse{Json: `{"port": 1}`}, nil
}

func (f *ownServerDaemon) AlterLocalConfig(_ context.Context, in *pb.AlterLocalConfigRequest, _ ...grpc.CallOption) (*pb.AlterLocalConfigResponse, error) {
	if !json.Valid([]byte(*in.Json)) {
		return nil, status.Error(codes.InvalidArgument, "the JSON ends too early")
	}
	f.saved = append(f.saved, *in.Json)
	return &pb.AlterLocalConfigResponse{}, nil
}

// useEditor makes an editor that leaves bad in the file the first time, and good after
// that. It notes what the file held each time it was opened. ask answers "Open it again?".
func useEditor(t *testing.T, bad, good string, ask func() (bool, error)) (opened func() []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "my editor") // a space, as in "Program Files"
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"1": bad, "2": good} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\ncd \"$(dirname \"$0\")\"\n" +
		"if [ -e seen1 ]; then n=2; else n=1; fi\ncat \"$2\" > seen$n\ncat $n > \"$2\"\n"
	if err := os.WriteFile(filepath.Join(dir, "edit"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", "  ") // set to nothing: $EDITOR counts
	t.Setenv("EDITOR", `"`+filepath.Join(dir, "edit")+`" --wait`)
	interactive, confirm, client := interactiveFn, confirmReopen, cachedClient
	t.Cleanup(func() { interactiveFn, confirmReopen, cachedClient = interactive, confirm, client })
	interactiveFn = func() bool { return true }
	confirmReopen = func(string, bool) (bool, error) { return ask() }
	return func() (texts []string) {
		for _, name := range []string{"seen1", "seen2"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				texts = append(texts, strings.TrimSpace(string(b)))
			}
		}
		return texts
	}
}

const badJSON, goodJSON = `{"port": 2, "typed": "a lot"`, `{"port": 2, "typed": "a lot"}`

func TestAMistakeInTheEditorCanBeCorrected(t *testing.T) {
	asked := 0
	opened := useEditor(t, badJSON, goodJSON, func() (bool, error) { asked++; return true, nil })
	t.Setenv("TMPDIR", t.TempDir())
	f := &ownServerDaemon{}
	cachedClient = f
	out := printed(t, func() {
		if err := cmdServerEdit(args{pos: []string{"c1"}}); err != nil {
			t.Error(err)
		}
	})
	if got := opened(); asked != 1 || !slices.Equal(got, []string{`{"port": 1}`, badJSON}) {
		t.Errorf("asked %d times, and the editor got %q; want one retry with the text as it was", asked, got)
	}
	if !slices.Equal(f.saved, []string{goodJSON}) || !strings.Contains(out, "Saved") || !strings.Contains(out, "ends too early") {
		t.Errorf("saved %q:\n%s", f.saved, out)
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "masir-*")); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
}

func TestStoppingAfterAMistakeKeepsTheText(t *testing.T) {
	for name, tc := range map[string]struct {
		ask  func() (bool, error)
		tty  bool
		code int
	}{
		"no":          {func() (bool, error) { return false, nil }, true, 1},
		"Esc":         {func() (bool, error) { return false, ui.ErrCancel }, true, 130},
		"no terminal": {func() (bool, error) { t.Error("asked without a terminal"); return true, nil }, false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			useEditor(t, badJSON, goodJSON, tc.ask)
			t.Setenv("TMPDIR", t.TempDir())
			interactiveFn = func() bool { return tc.tty }
			code := 0
			out := printed(t, func() {
				code = report(editText("masir-test-*.json", "{}", func(s string) error { _, err := editedMatch(s); return err }))
			})
			if code != tc.code || !strings.Contains(out, "unexpected end of JSON") {
				t.Errorf("exit %d, want %d:\n%s", code, tc.code, out)
			}
			path := regexp.MustCompile(`\S+masir-test-\S+\.json`).FindString(out)
			assertContent(t, path, badJSON)
			if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v: others can read the text", fi.Mode())
			}
		})
	}
}

// There is nothing to keep, and asking again would only open the same wrong editor.
func TestAnEditorThatDoesNotStartIsReportedOnce(t *testing.T) {
	useEditor(t, "", "", func() (bool, error) { t.Error("asked to open it again"); return false, nil })
	t.Setenv("EDITOR", "/nonexistent/editor")
	t.Setenv("TMPDIR", t.TempDir())
	if err := editText("masir-test-*", "{}", func(string) error { t.Error("saved"); return nil }); err == nil || !strings.Contains(err.Error(), "editor") {
		t.Errorf("err = %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "masir-*")); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
}

// What Go says about a command that failed, "exit status 1" or "exec: ...", is not masir's
// wording, and tells the person nothing about what to do.
func TestAnEditorThatFailsIsReportedInWords(t *testing.T) {
	for name, editor := range map[string]string{"it fails": "false", "it isn't there": "/nonexistent/editor"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("VISUAL", "")
			t.Setenv("EDITOR", editor)
			t.Setenv("TMPDIR", t.TempDir())
			err := editText("masir-test-*", "{}", func(string) error { t.Error("saved"); return nil })
			if err == nil || !strings.Contains(err.Error(), "editor") {
				t.Fatalf("err = %v", err)
			}
			for _, internal := range []string{"exit status", "exec:", "no such file", "not found"} {
				if strings.Contains(err.Error(), internal) {
					t.Errorf("%q shows %q", err, internal)
				}
			}
		})
	}
}

func TestEditorCommand(t *testing.T) {
	for _, tc := range []struct {
		visual, editor, goos string
		want                 []string
	}{
		{"", "", "linux", []string{"vi"}},
		{"", "", "windows", []string{"notepad"}},
		{"   ", "\t", "darwin", []string{"vi"}},
		{`""`, "nano", "linux", []string{"nano"}},
		{"code --wait", "nano", "linux", []string{"code", "--wait"}},
		{`"C:\Program Files\Code\Code.exe" --wait`, "", "windows", []string{`C:\Program Files\Code\Code.exe`, "--wait"}},
		{"", "'/Applications/My Editor' -a 'b c'", "darwin", []string{"/Applications/My Editor", "-a", "b c"}},
		{"", `perl -pi -e s/\d/2/`, "linux", []string{"perl", "-pi", "-e", `s/\d/2/`}},
	} {
		t.Setenv("VISUAL", tc.visual)
		t.Setenv("EDITOR", tc.editor)
		if got := editorCommand(tc.goos); !slices.Equal(got, tc.want) {
			t.Errorf("VISUAL=%q EDITOR=%q on %s: %q, want %q", tc.visual, tc.editor, tc.goos, got, tc.want)
		}
	}
}
