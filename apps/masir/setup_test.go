package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// setupDaemon answers as it is told to. What a real one does with a setup is tested beside
// it, in libs/masir-daemon/internal/server.
type setupDaemon struct {
	pb.DaemonServiceClient
	req *pb.ApplySetupRequest // the last one
	res *pb.ApplySetupResponse
	err error
	// what there is to export
	settings *pb.Settings
	subs     []*pb.Subscription
	rules    []*pb.RoutingRule
}

func (d *setupDaemon) ApplySetup(_ context.Context, req *pb.ApplySetupRequest, _ ...grpc.CallOption) (*pb.ApplySetupResponse, error) {
	d.req = req
	if d.res == nil && d.err == nil {
		return &pb.ApplySetupResponse{}, nil
	}
	return d.res, d.err
}
func (d *setupDaemon) GetStatus(context.Context, *pb.GetStatusRequest, ...grpc.CallOption) (*pb.GetStatusResponse, error) {
	return &pb.GetStatusResponse{Status: &pb.Status{Settings: d.settings}}, nil
}
func (d *setupDaemon) GetSettings(context.Context, *pb.GetSettingsRequest, ...grpc.CallOption) (*pb.GetSettingsResponse, error) {
	defaults := &pb.Settings{ProxyPort: 7890, DohDns: setupfile.PublicDNS}
	if d.settings == nil {
		d.settings = defaults
	}
	return &pb.GetSettingsResponse{Settings: d.settings, Defaults: defaults}, nil
}
func (d *setupDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	return &pb.ListSubscriptionsResponse{Subscriptions: d.subs}, nil
}
func (d *setupDaemon) ListOutbounds(context.Context, *pb.ListOutboundsRequest, ...grpc.CallOption) (*pb.ListOutboundsResponse, error) {
	return &pb.ListOutboundsResponse{}, nil
}
func (d *setupDaemon) ListInbounds(context.Context, *pb.ListInboundsRequest, ...grpc.CallOption) (*pb.ListInboundsResponse, error) {
	return &pb.ListInboundsResponse{}, nil
}
func (d *setupDaemon) ListRoutingRules(context.Context, *pb.ListRoutingRulesRequest, ...grpc.CallOption) (*pb.ListRoutingRulesResponse, error) {
	return &pb.ListRoutingRulesResponse{Rules: d.rules}, nil
}
func (d *setupDaemon) GetActiveConfig(context.Context, *pb.GetActiveConfigRequest, ...grpc.CallOption) (*pb.GetActiveConfigResponse, error) {
	return &pb.GetActiveConfigResponse{}, nil
}

const smallSetup = `{"version":1,"settings":{"mixedPort":7891}}`

func runSetup(t *testing.T, d *setupDaemon, argv ...string) (out, diagnostic string, code int) {
	t.Helper()
	return runJSONCommand(t, d, append([]string{"apply", setupFile(t)}, argv...)...)
}

func setupFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "setup.json")
	if err := os.WriteFile(path, []byte(smallSetup), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func exported(t *testing.T, d *setupDaemon, argv ...string) string {
	t.Helper()
	out, diagnostic, code := runJSONCommand(t, d, append([]string{"export"}, argv...)...)
	if code != 0 || diagnostic != "" {
		t.Fatalf("export: exit %d: %s", code, diagnostic)
	}
	return out
}

func contains(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%q is missing from:\n%s", w, text)
		}
	}
}

func someChanges() *pb.ApplySetupResponse {
	return &pb.ApplySetupResponse{
		Changes: []*pb.SetupChange{{Op: "add", Kind: "rule", Name: "ads", Detail: "goes to block"}, {Op: "change", Kind: "setting", Name: "mixedPort", Detail: "7890 → 7891"},
			{Op: "remove", Kind: "server", Name: "Lab"}, {Op: "change", Kind: "active server", Detail: `"Rome" of "Two"`}},
		NotInSetup: []*pb.SetupChange{{Kind: "inbound", Name: "extra"}},
	}
}

func TestApplyShowsWhatTheDaemonDid(t *testing.T) {
	d := &setupDaemon{res: someChanges()}
	out, diagnostic, code := runSetup(t, d)
	if code != 0 || diagnostic != "" || string(d.req.Setup) != smallSetup || d.req.DryRun || d.req.Prune {
		t.Errorf("exit %d, request %v: %s", code, d.req, diagnostic)
	}
	contains(t, out, `+ rule "ads": goes to block`, "~ setting mixedPort: 7890 → 7891", `- server "Lab"`, `~ active server: "Rome" of "Two"`,
		"--prune removes them", `inbound "extra"`, "The setup is in place: 4 changes.", "masir is off")

	out, _, code = runSetup(t, d, "--dry-run", "--prune", "--exit-code")
	if code != exitSetupChanged || !d.req.DryRun || !d.req.Prune {
		t.Errorf("exit %d, request %v", code, d.req)
	}
	contains(t, out, "4 changes would be made. Nothing was changed.", "kept all the same")

	d.res = nil
	if out, _, code = runSetup(t, d, "--exit-code"); code != 0 || !strings.Contains(out, "Nothing to change") {
		t.Errorf("exit %d: %s", code, out)
	}
	d.res = &pb.ApplySetupResponse{UnreadableSubscriptions: 1}
	_, diagnostic, _ = runSetup(t, d)
	contains(t, diagnostic, "can't read 1 saved subscription")
}

func TestApplyJSON(t *testing.T) {
	d := &setupDaemon{}
	for _, tc := range []struct {
		res  *pb.ApplySetupResponse
		argv []string
		want string
	}{
		{nil, nil, `{"changed":false,"dryRun":false,"changes":[],"notInFile":[]}`},
		{&pb.ApplySetupResponse{Changes: someChanges().Changes[:1], NotInSetup: someChanges().NotInSetup}, []string{"--dry-run"},
			`{"changed":true,"dryRun":true,"changes":[{"op":"add","kind":"rule","name":"ads","detail":"goes to block"}],"notInFile":[{"kind":"inbound","name":"extra"}]}`},
	} {
		d.res = tc.res
		if out, diagnostic, code := runSetup(t, d, append(tc.argv, "--json")...); strings.TrimSpace(out) != tc.want || diagnostic != "" || code != 0 {
			t.Errorf("exit %d\n%s%s\nwant %s", code, out, diagnostic, tc.want)
		}
	}
}

func setupErr(t *testing.T, code codes.Code, reason string, violations ...*errdetails.BadRequest_FieldViolation) error {
	t.Helper()
	st, err := status.New(code, "short").WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: reason}, &errdetails.BadRequest{FieldViolations: violations})
	if err != nil {
		t.Fatal(err)
	}
	return st.Err()
}

// Each failure has an exit code that says what a script can do about it, and only those that
// know it say that nothing changed.
func TestApplyFailures(t *testing.T) {
	many := slices.Repeat([]*errdetails.BadRequest_FieldViolation{{Description: "One more."}}, 24)
	for name, tc := range map[string]struct {
		err    error
		code   int
		reason string
		want   []string
	}{
		"a bad file": {setupErr(t, codes.InvalidArgument, "SETUP_INVALID", append([]*errdetails.BadRequest_FieldViolation{{Description: `Rule "a": it has no match.`}}, many...)...),
			exitInvalidSetup, "SETUP_INVALID", []string{"This setup can't be applied.", `Rule "a": it has no match.`, "and 5 more", "Nothing was changed."}},
		"a provider that is away": {setupErr(t, codes.Unavailable, "SETUP_FETCH_FAILED", &errdetails.BadRequest_FieldViolation{Field: "Work", Description: `Get "https://p.example/secret-token": dial tcp: connection refused`}),
			exitSetupFetch, "SETUP_FETCH_FAILED", []string{`"Work": `, "Nothing was changed.", "Apply the file again"}},
		"a port that is taken": {status.Error(codes.FailedPrecondition, "proxy: listen tcp 127.0.0.1:7891: bind: address already in use"),
			1, "", []string{"Couldn't apply the setup.", "7891", "Nothing was changed."}},
		"a certificate on this machine": {status.Error(codes.FailedPrecondition, "/outbounds/6 reads a certificate from a file, which masir doesn't allow while it runs with root rights"),
			1, "", []string{"reads a certificate from a file", "Nothing was changed."}},
		"files that can't be saved": {status.Error(codes.Internal, "save state: rename routing.json: operation not permitted"),
			1, "", []string{"routing.json: operation not permitted", "Nothing was changed."}},
		"files that can't be put back": {setupErr(t, codes.Internal, "SETUP_NOT_UNDONE"),
			1, "SETUP_NOT_UNDONE", []string{"couldn't put every file back", "masir daemon restart"}},
		"a tunnel on trial": {setupErr(t, codes.FailedPrecondition, "TUNNEL_ON_TRIAL"),
			1, "TUNNEL_ON_TRIAL", []string{"waits to be confirmed", "apply the file again", "Nothing was changed."}},
		"an older daemon": {status.Error(codes.Unimplemented, "unknown method ApplySetup"),
			1, "", []string{"older than this masir", "masir daemon ", "Nothing was changed."}},
		"no answer": {status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
			1, "", []string{"didn't answer", "may be applied or not", "isn't half done", "Apply the file again"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := &setupDaemon{err: tc.err}
			out, diagnostic, code := runSetup(t, d)
			if code != tc.code || out != "" {
				t.Errorf("exit %d, stdout %q", code, out)
			}
			contains(t, diagnostic, tc.want...)
			if strings.Contains(diagnostic, "secret-token") {
				t.Errorf("it shows an address:\n%s", diagnostic)
			}
			if strings.Contains(diagnostic, "TLS failed") {
				t.Errorf("advice about something else:\n%s", diagnostic)
			}
			if !slices.Contains(tc.want, "Nothing was changed.") && strings.Contains(diagnostic, "Nothing was changed") {
				t.Errorf("nobody knows that:\n%s", diagnostic)
			}
			out, diagnostic, code = runSetup(t, d, "--json")
			if code != tc.code || out != "" || !json.Valid([]byte(diagnostic)) || !strings.Contains(diagnostic, tc.reason) {
				t.Errorf("--json: exit %d, stdout %q, %s", code, out, diagnostic)
			}
		})
	}
}

func TestExport(t *testing.T) {
	d := &setupDaemon{settings: &pb.Settings{ProxyPort: 7891, DohDns: "https://dns.example/my-account"},
		subs:  []*pb.Subscription{{Id: "s", Name: "Work", Url: "https://p.example/secret-token", Configs: []*pb.SubscriptionConfig{{Id: "c", Name: "Berlin"}}}},
		rules: []*pb.RoutingRule{{RuleTag: "video", RuleJson: `{"domain":["a.example"]}`, Target: "config:s/c"}}}
	f, err := setupfile.Parse([]byte(exported(t, d)))
	if err != nil || f.Subscriptions[0].URL != "https://p.example/secret-token" || f.Rules[0].Via.String() != `"Berlin" of "Work"` || len(f.Settings) != 2 {
		t.Errorf("%+v, %v", f, err)
	}
	doc := exported(t, d, "--redact")
	contains(t, doc, `"name": "Work"`, `"mixedPort": 7891`)
	if strings.Contains(doc, "secret-token") || strings.Contains(doc, "my-account") {
		t.Errorf("a redacted setup:\n%s", doc)
	}

	// The settings of a file are those of `masir settings`.
	f, err = setupfile.Parse([]byte(exported(t, d, "--all-settings")))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range settingsTable {
		if _, ok := f.Settings[s.key]; !ok {
			t.Errorf("%s isn't in the file", s.key)
		}
		delete(f.Settings, s.key)
	}
	if len(f.Settings) > 0 {
		t.Errorf("`masir settings` doesn't have %v", f.Settings)
	}

	d.rules[0].Target, d.rules[0].TargetName = "config:s/gone", "Rome"
	_, diagnostic, code := runJSONCommand(t, d, "export")
	if code != 0 || !strings.Contains(diagnostic, `pinned to "Rome" of "Work", which isn't there any more`) {
		t.Errorf("exit %d: %s", code, diagnostic)
	}
}

func TestExportToAFile(t *testing.T) {
	d := &setupDaemon{}
	want := exported(t, d)
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := path
	if runtime.GOOS != "windows" {
		link = filepath.Join(dir, "link.json")
		if err := os.Symlink(path, link); err != nil {
			t.Fatal(err)
		}
	}
	out, diagnostic, code := runJSONCommand(t, d, "export", "-o", link)
	if code != 0 || strings.Contains(out, "version") || !strings.Contains(out, "Saved your setup to ") {
		t.Fatalf("exit %d\n%s%s", code, out, diagnostic)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("the file has %q, %v", got, err)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 2 {
		t.Errorf("something is left in the folder: %v", entries)
	}
	if _, diagnostic, code = runJSONCommand(t, d, "export", "-o", filepath.Join(dir, "no", "such")); code != 1 {
		t.Errorf("a folder that isn't there: exit %d, %s", code, diagnostic)
	}
}

// The note about secrets is for a person, and never in the document.
func TestExportSaysItHoldsSecrets(t *testing.T) {
	old := noteReader
	t.Cleanup(func() { noteReader = old })
	noteReader = func() bool { return true }
	d := &setupDaemon{subs: []*pb.Subscription{{Id: "s", Name: "Work", Url: "https://p.example/x"}}}
	out, diagnostic, _ := runJSONCommand(t, d, "export")
	if !json.Valid([]byte(out)) || strings.Count(diagnostic, "\n") != 1 || !strings.Contains(diagnostic, "--redact") {
		t.Errorf("stderr %q", diagnostic)
	}
	if exported(t, d, "--redact") == "" || exported(t, &setupDaemon{}) == "" {
		t.Error("no document")
	}
}

func TestApplyReadsStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
	go func() {
		_, _ = w.WriteString(smallSetup)
		w.Close()
	}()
	d := &setupDaemon{}
	if _, diagnostic, code := runJSONCommand(t, d, "apply", "-"); code != 0 || string(d.req.Setup) != smallSetup {
		t.Errorf("exit %d: %s", code, diagnostic)
	}
	d.req = nil
	if _, diagnostic, code := runJSONCommand(t, d, "apply", filepath.Join(t.TempDir(), "nope.json")); code != 1 || d.req != nil || !strings.Contains(diagnostic, "can't read the setup") {
		t.Errorf("a missing file: exit %d, %s", code, diagnostic)
	}
	var ce *codedError
	if _, err := readSetup("-", strings.NewReader(strings.Repeat(" ", setupfile.MaxSize+1))); !errors.As(err, &ce) || ce.code != exitInvalidSetup {
		t.Errorf("a huge file: %v", err)
	}
}

func TestApplyCompletesFileNames(t *testing.T) {
	for argv, want := range map[string]string{"apply": ":0", "apply|x.json": ":4"} {
		out, _, _ := runJSONCommand(t, &setupDaemon{}, append(append([]string{"__complete"}, strings.Split(argv, "|")...), "")...)
		if !strings.HasSuffix(strings.TrimSpace(out), want) {
			t.Errorf("%s: %q, want %s", argv, out, want)
		}
	}
}
