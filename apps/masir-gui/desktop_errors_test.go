package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestUpdateCheckCombinesFailuresWithoutShowingDiagnostics(t *testing.T) {
	a := newTestApp(ukServers())
	err := errors.Join(status.Error(codes.Unknown, `Get "https://api.github.com/releases": dial tcp: lookup api.github.com: no such host`), errors.New("mygo: checking for updates: io: read/write on closed pipe"))
	a.fail("Couldn't check for updates: ", err)
	want := "Couldn't check for updates. Check your internet connection and try again."
	if len(a.notices) != 1 || a.notices[0] != want {
		t.Fatalf("notices = %q", a.notices)
	}
}

func TestUnknownDiagnosticsStayOutOfUI(t *testing.T) {
	const raw = "internal failure\n/private/secret?token=private"
	for _, err := range []error{errors.New(raw), status.Error(codes.Unknown, raw)} {
		if got := inlineHint(err, "try again"); got != "Try again." {
			t.Fatal(got)
		}
	}
	if got := restartFailure(&versionMismatch{"1.2.3", raw}); strings.Contains(got, "private") {
		t.Fatal(got)
	}
}

func TestDesktopLogRedactsAndRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), desktopLogName)
	entry := diagnostics.Entry{Action: "Refresh subscription", Detail: "Get https://example.com/sub?token=secret\nlookup example.com: no such host vless://secret@host token=secret Bearer secret"}
	for i := 0; i < 3; i++ {
		if err := diagnostics.Append(path, entry); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		line := string(data)
		if strings.Contains(line, "secret") || strings.Contains(line, "example.com") || strings.Count(line, "\n") != 1 || !strings.Contains(line, "Refresh subscription") || !strings.Contains(line, "no such host") {
			t.Fatal(line)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatal(info.Mode())
		}
		if i > 0 {
			if _, err := os.Stat(path + ".1"); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Truncate(path, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDesktopLogDrainsFullCauses(t *testing.T) {
	path := filepath.Join(t.TempDir(), desktopLogName)
	stop := runFailureLog(path)
	recordFailure("Refresh subscription", strings.Repeat("retry failed ", 60)+"\nvia proxy: https://provider.example/token?secret=private: final cause")
	stop()
	stop() // OnQuit and the main defer can both drain the log
	entries, err := diagnostics.Recent(path, 10)
	if err != nil || len(entries) != 1 || !strings.Contains(entries[0].Detail, "final cause") || strings.Contains(entries[0].Detail, "private") {
		t.Fatalf("%v %v", entries, err)
	}
}

func TestRetryToastRunsOnceAndHidesRawError(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	calls := 0
	a.retryFailure("Couldn't check for updates", errors.New("GET https://private.example: no such host"), func() { calls++ })
	tt.Frame()
	if !tt.HasText("Couldn't check for updates") || strings.Contains(strings.Join(tt.Texts(), " "), "private.example") {
		t.Fatal(tt.Texts())
	}
	retry, foundRetry := tt.Find("Retry")
	dismiss, foundDismiss := tt.Find("Dismiss notification")
	message, foundMessage := tt.Find("Check your internet connection and try again.")
	icon, foundIcon := tt.Find("Notification status icon")
	if !foundRetry || !foundDismiss || !foundMessage || !foundIcon || retry.X <= message.X+message.W || retry.Y < dismiss.Y+dismiss.H || math.Abs(float64(retry.Y-message.Y)) > 1 || message.X != icon.X {
		t.Fatalf("expected Retry on the description line, below dismiss, and the description under the icon: retry=%v dismiss=%v message=%v icon=%v", retry, dismiss, message, icon)
	}
	card, _ := tt.Find("Notification: Error")
	if top, right := dismiss.Y-card.Y, card.X+card.W-dismiss.X-dismiss.W; math.Abs(float64(top-right)) > 0.1 {
		t.Fatalf("dismiss is %.1f from the top and %.1f from the right", top, right)
	}
	title, foundTitle := tt.Find("Couldn't check for updates")
	if !foundTitle || message.Y-(title.Y+title.H) > 3 || message.Y < title.Y+title.H {
		t.Fatalf("expected a compact gap below the title: title=%v message=%v", title, message)
	}
	if err := tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if calls != 1 || len(a.notices) != 0 {
		t.Fatalf("calls=%d, notices=%v", calls, a.notices)
	}
}

func TestDisconnectRetryRunsWhenTunnelStoppedButPowerSavedOn(t *testing.T) {
	f := ukServers()
	f.status.Settings.Power = true
	f.status.XrayRunning = false
	f.failPow = errors.New("the daemon went away")
	a := newTestApp(f)
	a.setPower(false)
	if len(a.notices) == 0 {
		t.Fatal("missing disconnect failure notice")
	}
	detail := a.noticeDetails[a.notices[len(a.notices)-1]]
	if detail.retry == nil {
		t.Fatal("disconnect failure has no retry action")
	}
	detail.retry()
	off := 0
	for _, call := range f.calls {
		if call == "power off" {
			off++
		}
	}
	if off != 2 {
		t.Fatalf("power off attempts = %d, calls=%v", off, f.calls)
	}
}

func TestPreconditionFailureHasGuidanceWithoutRetry(t *testing.T) {
	a := newTestApp(ukServers())
	tt := tester(a)
	st := status.New(codes.FailedPrecondition, "1 rule(s) can't be built with the installed geo data: r1")
	detailed, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "RULES_BROKEN"})
	if err != nil {
		t.Fatal(err)
	}
	a.retryFailure("Couldn't connect", detailed.Err(), func() { t.Error("retry should not be offered") })
	tt.Frame()
	if !tt.HasText("Some rules can't be built. Review them with masir rules check.") {
		t.Fatalf("texts = %v", tt.Texts())
	}
	if tt.HasText("Retry") {
		t.Fatal("deterministic precondition refusal offered Retry")
	}
}
