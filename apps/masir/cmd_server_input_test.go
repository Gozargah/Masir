package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const (
	testLink = "vless://S3CRET@example.com:443?security=tls&type=ws#Home"
	testJSON = `{"protocol":"vless","settings":{"id":"S3CRET"}}`
)

// serverDaemon has one server of the person's own and one of a provider's. Everything it
// returns holds a credential where a real daemon's answer would.
type serverDaemon struct {
	pb.DaemonServiceClient
	imported  []*pb.ImportLocalConfigsRequest
	altered   []*pb.AlterLocalConfigRequest
	edited    []*pb.AlterConfigRequest
	older     bool // than AlterConfig
	hasEdit   bool // Paris is edited, and the provider's version is beside it
	copied    []*pb.DuplicateConfigRequest
	removed   []string
	alterErr  error
	importErr error
}

func ownServer() *pb.SubscriptionConfig {
	return &pb.SubscriptionConfig{Id: "own1", Name: "Home", Protocol: "vless", ContentId: "v1", OutboundJson: testJSON}
}

func (f *serverDaemon) ListSubscriptions(context.Context, *pb.ListSubscriptionsRequest, ...grpc.CallOption) (*pb.ListSubscriptionsResponse, error) {
	provided := []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Paris", Protocol: "vless", ContentId: "p1", OutboundJson: testJSON}}
	if f.hasEdit {
		provided[0].EditedFrom = "cfg2"
		provided = append(provided, &pb.SubscriptionConfig{Id: "cfg2", Name: "Paris", Protocol: "vless", ContentId: "p2", OutboundJson: testJSON})
	}
	return &pb.ListSubscriptionsResponse{SupportsEditingConfigs: !f.older, Subscriptions: []*pb.Subscription{
		{Id: "local", Name: "My Servers", Local: true, Configs: []*pb.SubscriptionConfig{ownServer()}},
		{Id: "sub1", Name: "Provider", Configs: provided},
	}}, nil
}

func (f *serverDaemon) GetActiveConfig(context.Context, *pb.GetActiveConfigRequest, ...grpc.CallOption) (*pb.GetActiveConfigResponse, error) {
	return &pb.GetActiveConfigResponse{}, nil
}

func (f *serverDaemon) ImportLocalConfigs(_ context.Context, r *pb.ImportLocalConfigsRequest, _ ...grpc.CallOption) (*pb.ImportLocalConfigsResponse, error) {
	f.imported = append(f.imported, r)
	if f.importErr != nil {
		return nil, f.importErr
	}
	second := &pb.SubscriptionConfig{Id: "own2", Name: "Office & lab", Protocol: "trojan", Warning: "ECH was left out", OutboundJson: testJSON}
	return &pb.ImportLocalConfigsResponse{SubscriptionId: "local", Configs: []*pb.SubscriptionConfig{ownServer(), second}, Skipped: 2}, nil
}

func (f *serverDaemon) AlterLocalConfig(_ context.Context, r *pb.AlterLocalConfigRequest, _ ...grpc.CallOption) (*pb.AlterLocalConfigResponse, error) {
	f.altered = append(f.altered, r)
	if f.alterErr != nil {
		return nil, f.alterErr
	}
	c := ownServer()
	c.Name = "Home 2"
	return &pb.AlterLocalConfigResponse{Config: c}, nil
}

func (f *serverDaemon) AlterConfig(_ context.Context, r *pb.AlterConfigRequest, _ ...grpc.CallOption) (*pb.AlterConfigResponse, error) {
	f.edited = append(f.edited, r)
	if f.alterErr != nil {
		return nil, f.alterErr
	}
	return &pb.AlterConfigResponse{Config: &pb.SubscriptionConfig{Id: r.ConfigId, Name: "Paris 2", Protocol: "vless", OutboundJson: testJSON}}, nil
}

func (f *serverDaemon) DuplicateConfig(_ context.Context, r *pb.DuplicateConfigRequest, _ ...grpc.CallOption) (*pb.DuplicateConfigResponse, error) {
	f.copied = append(f.copied, r)
	return &pb.DuplicateConfigResponse{SubscriptionId: "local", Config: &pb.SubscriptionConfig{Id: "own3", Name: "Paris copy", Protocol: "vless", OutboundJson: testJSON}}, nil
}

func (f *serverDaemon) RemoveLocalConfig(_ context.Context, r *pb.RemoveLocalConfigRequest, _ ...grpc.CallOption) (*pb.RemoveLocalConfigResponse, error) {
	f.removed = append(f.removed, r.ConfigId)
	return &pb.RemoveLocalConfigResponse{}, nil
}

func (f *serverDaemon) RemoveConfig(_ context.Context, r *pb.RemoveConfigRequest, _ ...grpc.CallOption) (*pb.RemoveConfigResponse, error) {
	f.removed = append(f.removed, r.SubscriptionId+"/"+r.ConfigId)
	return &pb.RemoveConfigResponse{}, nil
}

func (f *serverDaemon) GetConfigShareLink(context.Context, *pb.GetConfigShareLinkRequest, ...grpc.CallOption) (*pb.GetConfigShareLinkResponse, error) {
	return &pb.GetConfigShareLinkResponse{Link: testLink}, nil
}

func tempFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// hugeFile is one byte over the limit, without writing 10 MB.
func hugeFile(t *testing.T) string {
	t.Helper()
	path := tempFile(t, "")
	if err := os.Truncate(path, maxServerInput+1); err != nil {
		t.Fatal(err)
	}
	return path
}

func setStdin(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

func TestServerInput(t *testing.T) {
	links := testLink + "\n" + strings.Replace(testLink, "Home", "Office", 1) + "\n"
	for _, tt := range []struct {
		name, stdin string
		argv        []string
		text        string // what reaches the daemon
	}{
		{"add a file", "", []string{"add", "--file", tempFile(t, links)}, links},
		{"add standard input", links, []string{"add", "-"}, links},
		{"add standard input by flag", links, []string{"add", "--file", "-"}, links},
		{"edit from a file", "", []string{"edit", "Home", "--file", tempFile(t, testJSON)}, testJSON},
		{"edit from standard input", testJSON, []string{"edit", "own1", "-"}, testJSON},
		{"edit from standard input by flag", testJSON, []string{"edit", "own1", "--file", "-"}, testJSON},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setStdin(t, tempFile(t, tt.stdin))
			f := &serverDaemon{}
			out, diagnostic, code := runJSONCommand(t, f, append([]string{"server"}, tt.argv...)...)
			if code != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, diagnostic)
			}
			if tt.argv[0] == "add" {
				if len(f.imported) != 1 || f.imported[0].Text != tt.text {
					t.Errorf("imported %v", f.imported)
				}
				return
			}
			if len(f.altered) != 1 || f.altered[0].GetJson() != tt.text || f.altered[0].ConfigId != "own1" || f.altered[0].ExpectedContentId != "v1" {
				t.Errorf("altered %v", f.altered)
			}
			if !strings.Contains(out, `Saved "Home 2"`) {
				t.Errorf("a rename in the JSON isn't reported: %q", out)
			}
		})
	}
}

func TestServerInputRefused(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, tt := range []struct {
		name, stdin string
		argv        []string
		want        string
	}{
		{"missing file", "", []string{"add", "--file", missing}, "missing.json"},
		{"a directory", "", []string{"add", "--file", t.TempDir()}, "an't read"},
		{"no path", "", []string{"add", "--file", ""}, "an't read"},
		{"a link as the path", "", []string{"add", "--file", testLink}, "an't read"},
		{"file too large", "", []string{"add", "--file", hugeFile(t)}, "larger than 10 MB"},
		{"standard input too large", hugeFile(t), []string{"add", "-"}, "larger than 10 MB"},
		{"empty file", "", []string{"add", "--file", tempFile(t, "\n")}, "is empty"},
		{"not text", "", []string{"add", "--file", tempFile(t, "\xff\xfe{\x00")}, "isn't UTF-8"},
		{"two sources", "", []string{"add", testLink, "--file", missing}, "not both"},
		{"nothing to add", "", []string{"add"}, "--file"},
		{"edit without a terminal", "", []string{"edit", "own1"}, "--file"},
		{"edit without a server", "", []string{"edit", "-"}, "masir server list"},
		{"edit from a missing file", "", []string{"edit", "own1", "--file", missing}, "missing.json"},
		{"edit from too large a file", "", []string{"edit", "own1", "--file", hugeFile(t)}, "larger than 10 MB"},
		{"edit from two sources", "", []string{"edit", "own1", "-", "--file", missing}, "not both"},
		{"edit with JSON as an argument", "", []string{"edit", "own1", testJSON}, "Too many arguments"},
		{"rename a provider's server", "", []string{"rename", "cfg1", "Lyon"}, "masir server edit cfg1"},
		{"remove a provider's server", "", []string{"remove", "Paris"}, "masir server copy cfg1"},
		{"remove without a server", "", []string{"remove"}, "name the servers"},
		{"remove a missing server", "", []string{"remove", "own1", "nope"}, "nope"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.stdin == "" {
				tt.stdin = tempFile(t, "")
			}
			setStdin(t, tt.stdin)
			f := &serverDaemon{}
			out, diagnostic, code := runJSONCommand(t, f, append([]string{"server"}, tt.argv...)...)
			all := out + diagnostic
			if code != 1 || !strings.Contains(strings.ToLower(all), strings.ToLower(tt.want)) {
				t.Errorf("exit=%d output=%q, want exit 1 and %q", code, all, tt.want)
			}
			if strings.Contains(all, "S3CRET") {
				t.Errorf("a credential is shown: %q", all)
			}
			if len(f.imported)+len(f.altered)+len(f.edited)+len(f.removed) != 0 {
				t.Error("the daemon was asked to change something")
			}
		})
	}
}

func TestEditingAProvidersServer(t *testing.T) {
	path := tempFile(t, testJSON)
	f := &serverDaemon{}
	out, diagnostic, code := runJSONCommand(t, f, "server", "edit", "Paris", "--file", path)
	if code != 0 || !strings.Contains(out, `Saved "Paris 2"`) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, diagnostic)
	}
	if len(f.altered) != 0 || len(f.edited) != 1 || f.edited[0].SubscriptionId != "sub1" || f.edited[0].ConfigId != "cfg1" || f.edited[0].Json != testJSON || f.edited[0].ExpectedContentId != "p1" {
		t.Fatalf("altered %v, edited %v", f.altered, f.edited)
	}

	f = &serverDaemon{alterErr: status.Error(codes.Aborted, `"Paris" changed since it was opened`)}
	out, diagnostic, code = runJSONCommand(t, f, "server", "edit", "cfg1", "--file", path)
	if all := out + diagnostic; code != 1 || !strings.Contains(all, "changed somewhere else") || !strings.Contains(all, "masir server edit cfg1") {
		t.Errorf("a conflict: exit=%d output=%q", code, all)
	}

	f = &serverDaemon{older: true}
	out, diagnostic, code = runJSONCommand(t, f, "server", "edit", "cfg1", "--file", path)
	if all := out + diagnostic; code == 0 || !strings.Contains(all, "older than this masir") || len(f.edited) != 0 {
		t.Errorf("an older daemon: exit=%d output=%q, edited %v", code, all, f.edited)
	}
	// The person's own need nothing new.
	if _, _, code = runJSONCommand(t, f, "server", "edit", "Home", "--file", path); code != 0 || len(f.altered) != 1 {
		t.Errorf("an own server with an older daemon: exit=%d, altered %v", code, f.altered)
	}
}

// An edit is listed beside the provider's server, and says what it is. A name means the edit,
// as it meant that server before; only its id means the provider's.
func TestEditedServersInTheCLI(t *testing.T) {
	f := &serverDaemon{hasEdit: true}
	run := func(argv ...string) string {
		t.Helper()
		out, diagnostic, code := runJSONCommand(t, f, append([]string{"server"}, argv...)...)
		if code != 0 {
			t.Fatalf("%q: exit %d, %s%s", argv, code, out, diagnostic)
		}
		return out
	}
	marked := map[string]bool{}
	for _, l := range strings.Split(run("list"), "\n") {
		for _, id := range []string{"own1", "cfg1", "cfg2"} {
			if strings.Contains(l, id) {
				marked[id] = strings.Contains(l, "edited")
			}
		}
	}
	if want := map[string]bool{"own1": false, "cfg1": true, "cfg2": false}; !maps.Equal(marked, want) {
		t.Errorf("marked as edited: %v, want %v", marked, want)
	}
	if out := run("list", "--json"); strings.Count(out, "editedFrom") != 1 || !regexp.MustCompile(`"editedFrom":\s*"cfg2"`).MatchString(out) {
		t.Errorf("as JSON: %s", out)
	}
	path := tempFile(t, testJSON)
	run("edit", "Paris", "--file", path)
	run("edit", "cfg2", "--file", path)
	if len(f.edited) != 2 || f.edited[0].ConfigId != "cfg1" || f.edited[1].ConfigId != "cfg2" {
		t.Errorf("edited %v", f.edited)
	}
	if out, diagnostic, code := runJSONCommand(t, f, "server", "remove", "cfg2"); code == 0 || len(f.removed) != 0 {
		t.Errorf("removed a provider's server: %s%s", out, diagnostic)
	}
	if out, diagnostic, code := runJSONCommand(t, f, "server", "rename", "Paris", "Lyon"); code == 0 || !strings.Contains(out+diagnostic, "masir server edit cfg1") {
		t.Errorf("renaming an edit: %s%s", out, diagnostic)
	}
	if out := run("remove", "Paris", "Home"); !strings.Contains(out, `Removed your edited "Paris". The provider's version stays.`) || !slices.Equal(f.removed, []string{"sub1/cfg1", "own1"}) {
		t.Errorf("removed %q: %s", f.removed, out)
	}
	res, err := f.ListSubscriptions(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var all []subNodes
	for _, s := range res.Subscriptions {
		all = append(all, subNodes{sub: s, configs: s.Configs})
	}
	if got := nodeCompletions(removableSubs(all)); !slices.Equal(got, []string{"own1\tHome (My Servers)", "cfg1\tParis (edited, Provider)"}) {
		t.Errorf("server remove offers %q", got)
	}
}

func TestServerEditRefusedByTheDaemon(t *testing.T) {
	path := tempFile(t, testJSON)
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"changed since", status.Error(codes.Aborted, `"Home" changed since it was opened`), "changed somewhere else"},
		{"two servers", status.Error(codes.InvalidArgument, "the JSON must describe one server, but it has 2: invalid argument"), "one server, but it has 2."},
		{"xray quotes a setting", status.Error(codes.InvalidArgument, `bad id "S3CRET": invalid argument`), "can't use this JSON"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &serverDaemon{alterErr: tt.err}
			out, diagnostic, code := runJSONCommand(t, f, "server", "edit", "Home", "--file", path)
			all := out + diagnostic
			if code != 1 || !strings.Contains(all, tt.want) || !strings.Contains(all, "The server is as it was.") {
				t.Errorf("exit=%d output=%q", code, all)
			}
			if strings.Contains(all, "S3CRET") || strings.Contains(all, "Saved") {
				t.Errorf("output=%q", all)
			}
			if len(f.altered) != 1 || f.altered[0].ExpectedContentId != "v1" {
				t.Errorf("altered %v", f.altered)
			}
		})
	}
}

func TestServerJSONOutput(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		want string
	}{
		{[]string{"add", "--file", tempFile(t, testLink), "--json"}, `{"servers":[` +
			`{"id":"own1","subscriptionId":"local","name":"Home","protocol":"vless"},` +
			`{"id":"own2","subscriptionId":"local","name":"Office & lab","protocol":"trojan","warning":"ECH was left out"}],"skipped":2}`},
		{[]string{"copy", "Paris", "--name", "Mine", "--json"}, `{"id":"own3","subscriptionId":"local","name":"Paris copy","protocol":"vless"}`},
		{[]string{"share", "Home", "--json"}, `{"id":"own1","subscriptionId":"local","name":"Home","protocol":"vless","link":"` + testLink + `"}`},
	} {
		t.Run(tt.argv[0], func(t *testing.T) {
			out, diagnostic, code := runJSONCommand(t, &serverDaemon{}, append([]string{"server"}, tt.argv...)...)
			if code != 0 || diagnostic != "" {
				t.Fatalf("exit=%d stderr=%q", code, diagnostic)
			}
			var got, want any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("invalid JSON %q: %v", out, err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			if string(g) != string(w) {
				t.Errorf("got  %s\nwant %s", g, w)
			}
			if tt.argv[0] == "share" && !strings.Contains(out, testLink) {
				t.Errorf("the link is escaped: %s", out)
			}
		})
	}
}

func TestServerJSONErrors(t *testing.T) {
	refused := &serverDaemon{importErr: status.Error(codes.InvalidArgument, "vless://S3CRET: invalid argument")}
	for _, tt := range []struct {
		name   string
		daemon *serverDaemon
		argv   []string
		want   string
	}{
		{"add nothing", &serverDaemon{}, []string{"add", "--json"}, "--file"},
		{"add a refused server", refused, []string{"add", testLink, "--json"}, "can't use this server"},
		{"share without a server", &serverDaemon{}, []string{"share", "--json"}, "With --json"},
		{"copy without a server", &serverDaemon{}, []string{"copy", "--json"}, "With --json"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, diagnostic, code := runJSONCommand(t, tt.daemon, append([]string{"server"}, tt.argv...)...)
			if out != "" || code != 1 || !json.Valid([]byte(diagnostic)) || !strings.Contains(diagnostic, tt.want) || strings.Contains(diagnostic, "S3CRET") {
				t.Errorf("exit=%d stdout=%q stderr=%q", code, out, diagnostic)
			}
		})
	}
}

// Only share prints what gives access to a server, because it is asked to.
func TestOnlyShareShowsCredentials(t *testing.T) {
	jsonFile := tempFile(t, testJSON)
	for _, argv := range [][]string{
		{"add", testLink},
		{"add", testLink, "--json"},
		{"add", "--file", jsonFile},
		{"list"},
		{"list", "--json"},
		{"copy", "Home"},
		{"copy", "Home", "--json"},
		{"rename", "Home", "Den"},
		{"edit", "Home", "--file", jsonFile},
		{"remove", "Home"},
	} {
		out, diagnostic, code := runJSONCommand(t, &serverDaemon{}, append([]string{"server"}, argv...)...)
		if all := out + diagnostic; code != 0 || strings.Contains(all, "S3CRET") || strings.Contains(all, "://") {
			t.Errorf("%v: exit=%d output=%q", argv[0], code, all)
		}
	}
	out, _, code := runJSONCommand(t, &serverDaemon{}, "server", "share", "Home")
	if code != 0 || out != testLink+"\n" {
		t.Errorf("share: exit=%d stdout=%q, want only the link", code, out)
	}
}

func TestServerFileFlagCompletesPaths(t *testing.T) {
	for _, command := range []string{"add", "edit"} {
		out, _, _ := runJSONCommand(t, &serverDaemon{}, "__complete", "server", command, "--file", "")
		if strings.TrimSpace(out) != ":0" { // the default directive: the shell offers files
			t.Errorf("%s --file completes %q", command, out)
		}
	}
}
