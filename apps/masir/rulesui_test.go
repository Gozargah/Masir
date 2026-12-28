package main

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// rulesDaemon answers the few calls the rules prompt makes; any other call panics on the
// nil embedded client, which is how a test notices an unexpected one.
type rulesDaemon struct {
	pb.DaemonServiceClient
	powerErrs    []error // returned by successive SetPower calls; then success
	powerCalls   int
	problems     []*pb.RuleProblem
	disabled     []*pb.SetRuleEnabledRequest
	checks       int
	statuses     int
	savedDiffers bool
	addErr       error
}

func (f *rulesDaemon) SetPower(context.Context, *pb.SetPowerRequest, ...grpc.CallOption) (*pb.SetPowerResponse, error) {
	f.powerCalls++
	if len(f.powerErrs) > 0 {
		err := f.powerErrs[0]
		f.powerErrs = f.powerErrs[1:]
		return nil, err
	}
	return &pb.SetPowerResponse{}, nil
}

func (f *rulesDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	f.statuses++
	return &pb.GetStatusResponse{Status: &pb.Status{RuleProblems: f.problems}}, nil
}

func (f *rulesDaemon) CheckRules(context.Context, *pb.CheckRulesRequest, ...grpc.CallOption) (*pb.CheckRulesResponse, error) {
	f.checks++
	return &pb.CheckRulesResponse{Problems: f.problems, SavedDiffers: f.savedDiffers}, nil
}

func (f *rulesDaemon) SetRuleEnabled(_ context.Context, in *pb.SetRuleEnabledRequest, _ ...grpc.CallOption) (*pb.SetRuleEnabledResponse, error) {
	f.disabled = append(f.disabled, in)
	return &pb.SetRuleEnabledResponse{}, nil
}

func useFake(t *testing.T, f *rulesDaemon) {
	t.Helper()
	old := cachedClient
	cachedClient = f
	t.Cleanup(func() { cachedClient = old; inRulesPrompt = false })
}

func brokenErr(t *testing.T) error {
	t.Helper()
	st, err := status.New(codes.FailedPrecondition, "1 rule(s) can't be built with the installed geo data: iran-direct").
		WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "RULES_BROKEN"})
	if err != nil {
		t.Fatal(err)
	}
	return st.Err()
}

var iranProblem = &pb.RuleProblem{RuleTag: "iran-direct", Missing: []string{"geoip:in-ir"}, Message: "geoip:in-ir isn't in geoip.dat"}

func setPower(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetPowerResponse, error) {
	return c.SetPower(ctx, &pb.SetPowerRequest{On: true})
}

func TestRefusalWithoutATerminalSaysWhatToDoAndChangesNothing(t *testing.T) {
	f := &rulesDaemon{powerErrs: []error{brokenErr(t)}, problems: []*pb.RuleProblem{iranProblem}}
	useFake(t, f)
	_, err := call(setPower)
	ue, ok := asUserError(err)
	wantAdvice := "masir rules disable " + quoteArg("iran-direct")
	if !ok || !strings.Contains(ue.details, "iran-direct") || ue.advice.cmds[0] != wantAdvice || ue.note == "" {
		t.Fatalf("err = %#v", err)
	}
	if f.powerCalls != 1 || len(f.disabled) != 0 {
		t.Errorf("power calls = %d, rules turned off = %v: with no terminal nothing is decided for the user", f.powerCalls, f.disabled)
	}
}

func TestRefusalIsRetriedOnceTheRulesCanRunAgain(t *testing.T) {
	f := &rulesDaemon{powerErrs: []error{brokenErr(t)}} // the daemon's own check now finds nothing
	useFake(t, f)
	if _, err := call(setPower); err != nil {
		t.Fatal(err)
	}
	if f.powerCalls != 2 || f.checks != 1 {
		t.Errorf("power calls = %d, checks = %d", f.powerCalls, f.checks)
	}
}

func TestOtherErrorsAreNotTouched(t *testing.T) {
	other := status.Error(codes.Internal, "boom")
	f := &rulesDaemon{powerErrs: []error{other}, problems: []*pb.RuleProblem{iranProblem}}
	useFake(t, f)
	if _, err := call(setPower); err != other {
		t.Fatalf("err = %v", err)
	}
	if f.checks != 0 || f.powerCalls != 1 {
		t.Errorf("checks = %d, power calls = %d", f.checks, f.powerCalls)
	}
}

func TestTurnOffNamesEveryRuleAndSaysWhy(t *testing.T) {
	f := &rulesDaemon{}
	useFake(t, f)
	err := turnOff([]*pb.RuleProblem{iranProblem, {RuleTag: "ai", Missing: []string{"geosite:category-ai-cn"}}})
	if err != nil || len(f.disabled) != 1 {
		t.Fatalf("err = %v, calls = %v", err, f.disabled)
	}
	req := f.disabled[0]
	if req.Enabled || strings.Join(req.RuleTags, ",") != "iran-direct,ai" ||
		!strings.Contains(req.Reason, "geoip:in-ir") || !strings.Contains(req.Reason, "geosite:category-ai-cn") {
		t.Fatalf("request = %+v", req)
	}
}

func TestProblemText(t *testing.T) {
	got := problemText([]*pb.RuleProblem{
		{RuleTag: "iran-direct", Message: "geoip:blacklist-ir isn't in geoip.dat; geoip:in-ir isn't in geoip.dat"},
		{RuleTag: "ssh", Message: "x", Suspended: true},
	})
	want := "iran-direct\n" +
		"  geoip:blacklist-ir isn't in geoip.dat\n" +
		"  geoip:in-ir isn't in geoip.dat\n" +
		"ssh\n  x\n  masir is running without this rule for now"
	if got != want {
		t.Fatalf("problemText =\n%s\nwant\n%s", got, want)
	}
}

func TestBrokenRulesAdviceIsRunnableAsItStands(t *testing.T) {
	adv := brokenRulesAdvice([]*pb.RuleProblem{{RuleTag: "iran-direct"}, {RuleTag: "ai"}})
	want := "masir rules disable " + quoteArg("iran-direct") + " " + quoteArg("ai")
	if len(adv.cmds) != 2 || adv.cmds[0] != want || adv.cmds[1] != "masir rules check" || strings.Contains(adv.text, "`") {
		t.Fatalf("advice = %+v, want command %q", adv, want)
	}
	spaced := brokenRulesAdvice([]*pb.RuleProblem{{RuleTag: "my rule"}})
	if !strings.Contains(spaced.cmds[0], quoteArg("my rule")) {
		t.Fatalf("rule name with a space wasn't quoted: %q", spaced.cmds[0])
	}
}

func TestBlockedGeoUpdateWithoutATerminalFailsAndNamesTheFlag(t *testing.T) {
	job := &pb.UpdateJob{State: pb.UpdateState_UPDATE_STATE_BLOCKED, BlockedRules: []*pb.RuleProblem{iranProblem}}
	if err := blockedGeoUpdate(job); err != errReported {
		t.Fatalf("err = %v, want errReported (a non-zero exit)", err)
	}
}

func TestPhrasesDoNotDoublePlurals(t *testing.T) {
	for n, want := range map[int]string{1: "1 of your rules", 2: "2 of your rules"} {
		if got := ofYourRules(n); got != want {
			t.Errorf("ofYourRules(%d) = %q, want %q", n, got, want)
		}
	}
	if got := counted(2, "rule"); got != "2 rules" {
		t.Errorf("counted = %q", got)
	}
}

func TestAnUpdateReportsRulesTheNewDaemonIsRunningWithout(t *testing.T) {
	f := &rulesDaemon{problems: []*pb.RuleProblem{{RuleTag: "iran-direct", Message: "geoip:in-ir isn't in geoip.dat", Suspended: true}}}
	useFake(t, f)
	warnIfRulesSuspended()
	if f.statuses != 1 {
		t.Fatalf("status calls = %d: the daemon decides which rules are suspended, the CLI asks it", f.statuses)
	}
	f2 := &rulesDaemon{}
	useFake(t, f2)
	warnIfRulesSuspended() // nothing suspended: quiet
	if f2.statuses != 1 {
		t.Fatalf("status calls = %d", f2.statuses)
	}
}

// rules check must not say "all can run" for the daemon's copy while the saved file, which an
// update or a restart will use, has rules that can't.
func TestRulesCheckSaysWhenTheSavedFileHasBrokenRules(t *testing.T) {
	f := &rulesDaemon{savedDiffers: true, problems: []*pb.RuleProblem{iranProblem}}
	useFake(t, f)
	if err := reportSavedFileDiffers(f.problems); err != errReported {
		t.Fatalf("err = %v, want a failing exit", err)
	}
	if err := reportSavedFileDiffers(nil); err != nil {
		t.Fatalf("an edited file that is fine is a warning, not a failure: %v", err)
	}
	if len(f.disabled) != 0 {
		t.Errorf("rules were turned off: the daemon doesn't have them")
	}
}

func TestAnUpdateRefusalPointsAtTheFileWhenThatIsWhereTheRulesAre(t *testing.T) {
	problems := []*pb.RuleProblem{iranProblem}
	useFake(t, &rulesDaemon{savedDiffers: true, problems: problems})
	adv, note := adviceForBrokenRules(problems)
	if len(adv.cmds) != 2 || adv.cmds[0] != "masir daemon restart" || !strings.Contains(note, "saved file") {
		t.Fatalf("advice = %+v, note = %q", adv, note)
	}
	useFake(t, &rulesDaemon{problems: problems})
	adv, note = adviceForBrokenRules(problems)
	if adv.cmds[0] != "masir rules disable "+quoteArg("iran-direct") || note != "Nothing was installed; what runs now is unchanged." {
		t.Fatalf("advice = %+v, note = %q", adv, note)
	}
}

// quitAtTheQuestion makes the person press Esc at the question about broken rules.
func quitAtTheQuestion(t *testing.T) {
	t.Helper()
	interactive, confirm := interactiveFn, confirmTurnOff
	t.Cleanup(func() { interactiveFn, confirmTurnOff = interactive, confirm })
	interactiveFn = func() bool { return true }
	confirmTurnOff = func(string, bool) (bool, error) { return false, ui.ErrCancel }
}

func (f *rulesDaemon) AddRouting(context.Context, *pb.AddRoutingRequest, ...grpc.CallOption) (*pb.AddRoutingResponse, error) {
	return nil, f.addErr
}

func (f *rulesDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{}, nil
}

func TestQuittingTheBrokenRulesQuestionIsNotAFailure(t *testing.T) {
	quitAtTheQuestion(t)
	for name, run := range map[string]func() error{
		"connect": func() error { return cmdConnect(args{flags: map[string][]string{"proxy": {"true"}}}) },
		"rules add": func() error {
			return cmdRulesAdd(args{flags: map[string][]string{"domain": {"example.com"}, "outbound": {"direct"}}})
		},
	} {
		useFake(t, &rulesDaemon{powerErrs: []error{brokenErr(t)}, addErr: brokenErr(t), problems: []*pb.RuleProblem{iranProblem}})
		code := 0
		out := printed(t, func() { code = report(run()) })
		if code != 130 || strings.Contains(out, "Couldn't") || strings.Contains(out, "error:") {
			t.Errorf("%s: exit %d, want 130 and no failure:\n%s", name, code, out)
		}
	}
}
