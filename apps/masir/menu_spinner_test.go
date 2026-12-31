package main

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// menuDaemon is a rulesDaemon that connect needs no password for.
type menuDaemon struct{ rulesDaemon }

func (*menuDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{Privileged: true, Settings: &pb.Settings{}}}, nil
}

const backInTheMenu = "BACK IN THE MENU"

// A command that the person quits returns to the menu with its spinner still running, and
// the frames would land on the menu. Only a terminal has spinners, so this test runs
// itself again inside script(1).
func TestTheMenuEndsTheSpinnerOfACancelledCommand(t *testing.T) {
	if os.Getenv("MASIR_TEST_MENU") != "" {
		quitAtTheQuestion(t)
		remote := remoteSession
		t.Cleanup(func() { remoteSession = remote })
		remoteSession = func() bool { return false } // the test may run over SSH
		old := cachedClient
		t.Cleanup(func() { cachedClient = old; inRulesPrompt = false })
		cachedClient = &menuDaemon{rulesDaemon{powerErrs: []error{brokenErr(t)}, problems: []*pb.RuleProblem{iranProblem}}}
		opened := 0
		oldAsk := askMenu
		t.Cleanup(func() { askMenu = oldAsk })
		askMenu = func(_ string, items []menuItem, _ string) (*menuItem, error) {
			if opened++; opened == 1 {
				return &items[0], nil // Connect
			}
			os.Stdout.WriteString(backInTheMenu)
			time.Sleep(500 * time.Millisecond) // several frames
			return nil, nil
		}
		if err := menu(); err != nil {
			t.Fatal(err)
		}
		return
	}
	script, err := exec.LookPath("script")
	if err != nil || (runtime.GOOS != "darwin" && runtime.GOOS != "linux") {
		t.Skip("needs script(1) for a terminal")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"-q", "/dev/null", exe, "-test.run=^" + t.Name() + "$"}
	if runtime.GOOS == "linux" {
		argv = []string{"-qec", "'" + exe + "' '-test.run=^" + t.Name() + "$'", "/dev/null"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, script, argv...)
	cmd.Env = append(os.Environ(), "MASIR_TEST_MENU=1", "TERM=xterm", "CI=") // with CI set, go-clack doesn't animate
	b, err := cmd.CombinedOutput()
	before, after, ok := strings.Cut(string(b), backInTheMenu)
	if err != nil || !ok || !strings.Contains(before, "Rules that can't run") {
		t.Fatalf("%v: the question or the menu after it is missing:\n%q", err, b)
	}
	if strings.Contains(after, "Connecting") {
		t.Errorf("the spinner draws over the menu:\n%q", after)
	}
	if !strings.Contains(before, "Cancelled") {
		t.Errorf("the spinner doesn't say how it ended:\n%q", before)
	}
}
