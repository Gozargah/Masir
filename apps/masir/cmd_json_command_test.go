package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
)

type jsonCommandDaemon struct {
	pb.DaemonServiceClient
	subs       []*pb.Subscription
	selectErr  error
	selections int
	testErrs   map[string]error // by subscription id
	xrayConfig string           // empty while masir is off
}

func (f *jsonCommandDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: f.subs}, nil
}
func (f *jsonCommandDaemon) SelectConfig(context.Context, *pb.SelectConfigRequest, ...grpc.CallOption) (*pb.SelectConfigResponse, error) {
	f.selections++
	return &pb.SelectConfigResponse{}, f.selectErr
}
func (f *jsonCommandDaemon) CheckRules(context.Context, *pb.CheckRulesRequest, ...grpc.CallOption) (*pb.CheckRulesResponse, error) {
	return &pb.CheckRulesResponse{Problems: []*pb.RuleProblem{iranProblem}}, nil
}
func (f *jsonCommandDaemon) GetActiveConfig(context.Context, *pb.GetActiveConfigRequest, ...grpc.CallOption) (*pb.GetActiveConfigResponse, error) {
	return nil, errors.New("active lookup failed")
}

func (f *jsonCommandDaemon) GetXrayConfig(context.Context, *pb.GetXrayConfigRequest, ...grpc.CallOption) (*pb.GetXrayConfigResponse, error) {
	return &pb.GetXrayConfigResponse{Json: f.xrayConfig}, nil
}

// Exercise runE as well as the command: advice is rendered only when errors are
// reported. The embedded nil client also catches any unexpected recovery RPC.
func runJSONCommand(t *testing.T, f pb.DaemonServiceClient, argv ...string) (string, string, int) {
	t.Helper()
	oldClient, oldExit, oldErr := cachedClient, exitStatus, lastErr
	cachedClient, exitStatus = f, 0
	defer func() { cachedClient, exitStatus, lastErr = oldClient, oldExit, oldErr }()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = oldOut, oldStderr }()
	executeErr := executeCLI(context.Background(), argv)
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldOut, oldStderr
	out, _ := io.ReadAll(outR)
	diagnostic, _ := io.ReadAll(errR)
	outR.Close()
	errR.Close()
	if executeErr != nil {
		exitStatus = 1 // main exits 1 when Fang returns a usage error.
	}
	return string(out), string(diagnostic), exitStatus
}
func TestJSONCommandErrorsKeepStdoutEmpty(t *testing.T) {
	sub := &pb.Subscription{Id: "sub1", Configs: []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Germany"}}}
	tests := []struct {
		name   string
		argv   []string
		daemon *jsonCommandDaemon
		want   string
	}{
		{"extra arguments", []string{"use", "cfg1", "extra", "--json"}, &jsonCommandDaemon{}, "Too many arguments"},
		{"alias extra arguments", []string{"sub", "use", "cfg1", "extra", "--json"}, &jsonCommandDaemon{}, "Too many arguments"},
		{"list arguments", []string{"sub", "list", "extra", "--json"}, &jsonCommandDaemon{}, "takes no arguments"},
		{"empty", []string{"use", "cfg1", "--json"}, &jsonCommandDaemon{}, "There are no subscriptions"},
		{"empty fastest", []string{"use", "--fastest", "--json"}, &jsonCommandDaemon{}, "There are no subscriptions"},
		{"missing id", []string{"use", "--json"}, &jsonCommandDaemon{subs: []*pb.Subscription{sub}}, "pass a proxy id"},
		{"broken rules", []string{"use", "cfg1", "--json"}, &jsonCommandDaemon{subs: []*pb.Subscription{sub}, selectErr: brokenErr(t)}, "can't be built"},
		{"alias broken rules", []string{"sub", "use", "cfg1", "--json"}, &jsonCommandDaemon{subs: []*pb.Subscription{sub}, selectErr: brokenErr(t)}, "can't be built"},
		{"active lookup", []string{"sub", "list", "--json"}, &jsonCommandDaemon{}, "active lookup failed"},
		{"bare sub", []string{"sub", "--json"}, &jsonCommandDaemon{}, "active lookup failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, diagnostic, code := runJSONCommand(t, tt.daemon, tt.argv...)
			if out != "" {
				t.Errorf("stdout = %q, want empty", out)
			}
			if code != 1 || !strings.Contains(diagnostic, tt.want) {
				t.Errorf("exit=%d stderr=%q, want exit 1 containing %q", code, diagnostic, tt.want)
			}
			if !json.Valid([]byte(diagnostic)) {
				t.Errorf("invalid error JSON: %q", diagnostic)
			}
			if strings.Contains(diagnostic, "\x1b") {
				t.Errorf("ANSI in stderr: %q", diagnostic)
			}
			if tt.daemon.selectErr != nil && tt.daemon.selections != 1 {
				t.Errorf("selection retried %d times", tt.daemon.selections)
			}
		})
	}
}
func TestJSONUseCommandSuccess(t *testing.T) {
	f := &jsonCommandDaemon{subs: []*pb.Subscription{{Id: "sub1", Configs: []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Germany"}}}}}
	out, diagnostic, code := runJSONCommand(t, f, "use", "cfg1", "--json")
	if code != 0 || diagnostic != "" || !json.Valid([]byte(out)) || f.selections != 1 {
		t.Fatalf("exit=%d stderr=%q stdout=%q selections=%d", code, diagnostic, out, f.selections)
	}
}

func TestJSONInputKeepsHumanUsageReporting(t *testing.T) {
	for _, command := range []string{"add", "edit"} {
		t.Run(command, func(t *testing.T) {
			out, diagnostic, code := runJSONCommand(t, &jsonCommandDaemon{}, "rules", command, "one", "extra", "--json", `{"domain":["example.com"]}`)
			if code != 1 || out != "" || !strings.Contains(diagnostic, "See the usage:") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, diagnostic)
			}
		})
	}
}

// `masir get-config > config.json` must not leave advice in the file.
func TestAPipedFailureLeavesStdoutEmpty(t *testing.T) {
	oldAlive, oldDial := daemonAliveFn, daemonDial
	t.Cleanup(func() { daemonAliveFn, daemonDial = oldAlive, oldDial })
	for _, tt := range []struct {
		argv []string
		want []string
	}{
		{[]string{"get-config"}, []string{"Xray isn't running", "Start it with:", "masir connect"}},
		{[]string{"use", "cfg1"}, []string{"can't run with the installed geo data", "geoip:in-ir isn't in geoip.dat", "masir rules check", "Nothing was changed."}},
		{[]string{"use", "a", "b"}, []string{"Too many arguments", "masir use --help"}},
	} {
		f := &jsonCommandDaemon{subs: []*pb.Subscription{{Id: "sub1", Configs: []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Germany"}}}}, selectErr: brokenErr(t)}
		daemonAliveFn = func() bool { return true }
		daemonDial = func() (pb.DaemonServiceClient, error) { return f, nil }
		out, diagnostic, code := runJSONCommand(t, f, tt.argv...)
		if code != 1 || out != "" {
			t.Errorf("%v: exit %d, stdout = %q, want it empty", tt.argv, code, out)
		}
		for _, want := range tt.want {
			if !strings.Contains(diagnostic, want) {
				t.Errorf("%v: stderr lacks %q:\n%s", tt.argv, want, diagnostic)
			}
		}
	}
}

// The config is for any Xray, and what it can't do is said where it doesn't end up in it.
func TestGetConfigIsForAnyXray(t *testing.T) {
	// The command looks for a daemon itself. Without these it finds the one of whoever runs
	// the tests, and prints their servers.
	oldAlive, oldDial := daemonAliveFn, daemonDial
	t.Cleanup(func() { daemonAliveFn, daemonDial = oldAlive, oldDial })
	f := &jsonCommandDaemon{xrayConfig: `{"inbounds":[{"tag":"masir-proxy","protocol":"mixed","port":1}],"outbounds":[{"tag":"direct","protocol":"freedom"}],` +
		`"routing":{"balancers":[{"tag":"masir-fallback","selector":["direct"]}],"rules":[{"ruleTag":"masir-default-route","network":"tcp,udp","balancerTag":"masir-fallback"}]}}`}
	daemonAliveFn = func() bool { return true }
	daemonDial = func() (pb.DaemonServiceClient, error) { return f, nil }
	out, diagnostic, code := runJSONCommand(t, f, "config")
	if code != 0 || !json.Valid([]byte(out)) || strings.Contains(out, "masir") {
		t.Errorf("exit %d, stdout = %s", code, out)
	}
	if !strings.Contains(diagnostic, "note: Turn masir off") {
		t.Errorf("stderr = %q", diagnostic)
	}
	out, diagnostic, code = runJSONCommand(t, f, "get-config", "--raw")
	if code != 0 || !strings.Contains(out, "masir-fallback") || diagnostic != "" {
		t.Errorf("--raw: exit %d, stdout = %s, stderr = %q", code, out, diagnostic)
	}
	f.xrayConfig = `{"masirTomorrow":{}}`
	out, diagnostic, code = runJSONCommand(t, f, "get-config")
	if code != 1 || out != "" || !strings.Contains(diagnostic, "masirTomorrow") || !strings.Contains(diagnostic, "--raw") {
		t.Errorf("a newer daemon: exit %d, stdout = %q, stderr = %q", code, out, diagnostic)
	}
}

// Without a daemon nothing runs, which is all there is to say. Starting one to say it
// would leave a daemon behind, or refuse because the service is stopped.
func TestGetConfigStartsNoDaemon(t *testing.T) {
	oldAlive, oldEnsure, oldInstalled, oldClient := daemonAliveFn, daemonEnsure, serviceIsInstalled, cachedClient
	t.Cleanup(func() {
		daemonAliveFn, daemonEnsure, serviceIsInstalled, cachedClient = oldAlive, oldEnsure, oldInstalled, oldClient
	})
	daemonAliveFn = func() bool { return false }
	daemonEnsure = func(bool) error { t.Error("started a daemon"); return errors.New("not in a test") }
	for service, next := range map[bool]string{false: "masir connect", true: "masir daemon start"} {
		serviceIsInstalled = func() bool { return service }
		var code int
		out := printed(t, func() {
			cachedClient = nil
			code = report(cmdGetConfig(args{}))
		})
		if code != 1 || !strings.Contains(out, "Xray isn't running") || !strings.Contains(out, next) {
			t.Errorf("service installed %v: exit %d, want advice to run %s:\n%s", service, code, next, out)
		}
	}
}

func TestReportJSONPreservesCodedExit(t *testing.T) {
	oldVerbose := verboseErrors
	verboseErrors = false
	t.Cleanup(func() { verboseErrors = oldVerbose })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldErr := os.Stderr
	os.Stderr = w
	code := reportJSON(coded(exitInstallerBusy, errors.New("another installer is running")))
	w.Close()
	os.Stderr = oldErr
	raw, _ := io.ReadAll(r)
	r.Close()
	if code != exitInstallerBusy {
		t.Fatalf("reportJSON exit = %d, want %d", code, exitInstallerBusy)
	}
	var doc struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid JSON %q: %v", raw, err)
	}
	if doc.Code != "installer_busy" || !strings.Contains(doc.Error, "another installer") {
		t.Fatalf("doc = %+v", doc)
	}
}

func TestJSONOutputRequiresBooleanFlag(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		want bool
	}{
		{[]string{"use", "--json"}, true},
		{[]string{"use", "--json=false"}, false},
		{[]string{"use"}, false},
		{[]string{"rules", "add", "--json", `{"domain":["example.com"]}`}, false},
		{[]string{"rules", "edit", "--json", `{"domain":["example.com"]}`}, false},
	} {
		root := rootCmd()
		cmd, rest, err := root.Find(tt.argv)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.ParseFlags(rest); err != nil {
			t.Fatal(err)
		}
		if got := jsonOutput(cmd); got != tt.want {
			t.Errorf("jsonOutput(%v)=%v, want %v", tt.argv, got, tt.want)
		}
	}
}
