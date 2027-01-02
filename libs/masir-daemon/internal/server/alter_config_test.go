package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// editedProvider has the subscription One with Berlin, which is selected, and Paris, to which
// a rule is pinned.
func editedProvider(t *testing.T) (s *Server, p *provider, sub string, ids map[string]string) {
	t.Helper()
	ctx := context.Background()
	p = newProvider(t)
	s = newTestServer(t)
	on(t, s)
	added, err := s.AddSubscription(ctx, &pb.AddSubscriptionRequest{Url: p.URL + "/one-token", Name: "One"})
	if err != nil {
		t.Fatal(err)
	}
	sub, ids = added.Subscription.Id, map[string]string{}
	for _, c := range listedConfigs(t, s, sub) {
		ids[c.Name] = c.Id
	}
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: sub, ConfigId: ids["Berlin"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "pin", RuleJson: `{"domain":["full:pin.test"]}`, Target: "config:" + sub + "/" + ids["Paris"]}); err != nil {
		t.Fatal(err)
	}
	return s, p, sub, ids
}

func listedConfigs(t *testing.T, s *Server, sub string) []*pb.SubscriptionConfig {
	t.Helper()
	got, err := s.GetSubscription(context.Background(), &pb.GetSubscriptionRequest{Id: sub})
	if err != nil {
		t.Fatal(err)
	}
	return got.Configs
}

func listedConfig(t *testing.T, s *Server, sub, id string) *pb.SubscriptionConfig {
	t.Helper()
	for _, c := range listedConfigs(t, s, sub) {
		if c.Id == id {
			return c
		}
	}
	t.Fatalf("%s is gone", id)
	return nil
}

func runs(s *Server, host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Contains(string(s.config), host)
}

func TestEditingAProvidersServer(t *testing.T) {
	ctx := context.Background()
	s, p, sub, ids := editedProvider(t)
	alter := func(server, doc, expected string) (*pb.SubscriptionConfig, error) {
		res, err := s.AlterConfig(ctx, &pb.AlterConfigRequest{SubscriptionId: sub, ConfigId: ids[server], Json: doc, ExpectedContentId: expected})
		return res.GetConfig(), err
	}
	opened := listedConfig(t, s, sub, ids["Berlin"]).ContentId
	for server, host := range map[string]string{"Berlin": "mine.example.com", "Paris": "pinned.example.com"} {
		c, err := alter(server, named("My "+server, host), listedConfig(t, s, sub, ids[server]).ContentId)
		if err != nil {
			t.Fatal(err)
		}
		if c.Id != ids[server] || c.Name != "My "+server || c.Address != host || !runs(s, host) {
			t.Fatalf("the edit isn't what runs: %+v", c)
		}
	}
	if got := route(t, s, "pin.test"); got != "sub-"+sub+"-"+ids["Paris"] {
		t.Fatalf("pinned rule -> %s after an edit", got)
	}
	if st := statusOf(t, s); st.ActiveConfigId != ids["Berlin"] || st.ActiveConfigName != "My Berlin" || st.ActiveStale || st.FellBackRules != 0 {
		t.Fatalf("status = %+v", st)
	}
	doc, err := s.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: sub, ConfigId: ids["Berlin"]})
	if err != nil || !strings.Contains(doc.Json, "mine.example.com") {
		t.Fatalf("opened again = %s, %v", doc.GetJson(), err)
	}

	for name, tc := range map[string]struct {
		doc, expected string
		want          codes.Code
	}{
		"invalid JSON":             {"{", "", codes.InvalidArgument},
		"a setting Xray refuses":   {strings.Replace(named("X", "x.example.com"), `"streamSettings":{`, `"streamSettings":{"network":"nope",`, 1), "", codes.InvalidArgument},
		"opened before the change": {named("X", "x.example.com"), opened, codes.Aborted},
	} {
		if _, err := alter("Berlin", tc.doc, tc.expected); status.Code(err) != tc.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	// One that passes the checks and can't be applied is put back.
	s.shuttingDown.Store(true)
	_, err = alter("Berlin", named("X", "x.example.com"), "")
	s.shuttingDown.Store(false)
	if err == nil {
		t.Error("an edit that wasn't applied was reported as saved")
	}
	if c := listedConfig(t, s, sub, ids["Berlin"]); c.Name != "My Berlin" || c.Address != "mine.example.com" {
		t.Fatalf("a refused edit left %+v", c)
	}

	refresh := func(names ...string) {
		t.Helper()
		p.set("/one-token", names...)
		if _, err := s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: sub}); err != nil {
			t.Fatal(err)
		}
		if !runs(s, "mine.example.com") || !runs(s, "pinned.example.com") {
			t.Fatalf("a refresh to %q took an edit away", names)
		}
	}
	refresh("Paris", "Berlin", "Madrid")
	wantConfigs(t, s, sub, "My Paris* Paris My Berlin* Berlin Madrid")
	refresh("Berlin@moved")
	wantConfigs(t, s, sub, "My Paris* My Berlin* Berlin")
	if st := statusOf(t, s); st.ActiveConfigName != "My Berlin" || st.FellBackRules != 0 {
		t.Fatalf("status = %+v", st)
	}

	// Deleted, the edit leaves the provider's version in its place, and nothing where the
	// provider has dropped the server.
	remove := func(id string) error {
		_, err := s.RemoveConfig(ctx, &pb.RemoveConfigRequest{SubscriptionId: sub, ConfigId: id})
		return err
	}
	for _, name := range []string{"Berlin", "Paris"} {
		if err := remove(ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	wantConfigs(t, s, sub, "Berlin")
	if st := statusOf(t, s); runs(s, "mine.example.com") || !runs(s, "moved.example.com") || st.ActiveConfigId != ids["Berlin"] || st.ActiveConfigName != "Berlin" || st.ActiveStale {
		t.Fatalf("the provider's version doesn't run: %+v", st)
	}
	if st := statusOf(t, s); runs(s, "pinned.example.com") || st.FellBackRules != 1 {
		t.Fatalf("a deleted server still runs: %+v", st)
	}
	if err := remove(ids["Berlin"]); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("deleting a provider's server: %v", err)
	}
}

// wantConfigs checks the names a client lists, the person's versions with a star.
func wantConfigs(t *testing.T, s *Server, sub, want string) {
	t.Helper()
	var names []string
	for _, c := range listedConfigs(t, s, sub) {
		if c.EditedFrom != "" {
			c.Name += "*"
		}
		names = append(names, c.Name)
	}
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("servers = %s, want %s", got, want)
	}
}

// A rule can be pinned to the provider's version beside an edit. It goes on with it when the
// edit ends, in either way.
func TestARuleOnTheProvidersVersionOutlivesTheEdit(t *testing.T) {
	ctx := context.Background()
	s, _, sub, ids := editedProvider(t)
	doc, err := s.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: sub, ConfigId: ids["Paris"]})
	if err != nil {
		t.Fatal(err)
	}
	alter := func(json string) *pb.SubscriptionConfig {
		t.Helper()
		res, err := s.AlterConfig(ctx, &pb.AlterConfigRequest{SubscriptionId: sub, ConfigId: ids["Paris"], Json: json})
		if err != nil {
			t.Fatal(err)
		}
		return res.Config
	}
	for name, end := range map[string]func(){
		"deleted": func() {
			_, err = s.RemoveConfig(ctx, &pb.RemoveConfigRequest{SubscriptionId: sub, ConfigId: ids["Paris"]})
		},
		"saved back": func() { alter(doc.Json) },
	} {
		theirs := alter(named("Lutetia", "mine.example.com")).EditedFrom
		if _, err := s.AlterRouting(ctx, &pb.AlterRoutingRequest{RuleTag: "pin", Target: new("config:" + sub + "/" + theirs)}); err != nil {
			t.Fatal(err)
		}
		if got := route(t, s, "pin.test"); got != "sub-"+sub+"-"+theirs {
			t.Fatalf("pinned rule -> %s", got)
		}
		if end(); err != nil {
			t.Fatal(err)
		}
		if got := route(t, s, "pin.test"); got != "sub-"+sub+"-"+ids["Paris"] || statusOf(t, s).FellBackRules != 0 {
			t.Fatalf("%s: pinned rule -> %s", name, got)
		}
	}
}

// A provider's document is no more trusted for having been edited here.
func TestEditingAProvidersServerRefusesLocalFilesForRoot(t *testing.T) {
	s, _, sub, ids := editedProvider(t)
	s.id.Privileged = true
	defer func() { s.id.Privileged = false }()
	bad := strings.Replace(named("X", "x.example.com"), `"security":"tls"`, `"security":"tls","tlsSettings":{"masterKeyLog":"/tmp/keys"}`, 1)
	if _, err := s.AlterConfig(context.Background(), &pb.AlterConfigRequest{SubscriptionId: sub, ConfigId: ids["Berlin"], Json: bad}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("edit naming a file: %v", err)
	}
}

// A setup file says nothing about edits: applying one leaves them, and names the provider's
// version, which is what another machine has.
func TestASetupLeavesEditsAlone(t *testing.T) {
	ctx := context.Background()
	s, p, sub, ids := editedProvider(t)
	for server, host := range map[string]string{"Berlin": "mine.example.com", "Paris": "pinned.example.com"} {
		if _, err := s.AlterConfig(ctx, &pb.AlterConfigRequest{SubscriptionId: sub, ConfigId: ids[server], Json: named(server, host)}); err != nil {
			t.Fatal(err)
		}
	}
	doc, notes := export(t, s)
	contains(t, doc, `"Berlin"`, `"Paris"`)
	if strings.Contains(doc, `"number"`) { // as if there were two of them everywhere
		t.Fatalf("the file counts servers no other machine has:\n%s", doc)
	}
	contains(t, strings.Join(notes, "\n"), "aren't in this file")
	if res := apply(t, s, doc); len(res.Changes) != 0 {
		t.Fatalf("applying what was exported changed\n%s", lines(res.Changes))
	}
	other := newTestServer(t)
	apply(t, other, doc)
	if a, err := other.subs.Active(); err != nil || a.Name != "Berlin" {
		t.Fatalf("another machine uses %+v, %v", a, err)
	}

	apply(t, s, strings.Replace(doc, `"One"`, `"Uno"`, -1))
	wantConfigs(t, s, sub, "Berlin* Berlin Paris* Paris")
	if !runs(s, "mine.example.com") || !runs(s, "pinned.example.com") {
		t.Fatal("renaming the subscription took an edit out of use")
	}
	// A server the file names that isn't there yet takes a refresh.
	p.set("/one-token", "Berlin", "Paris@moved", "Madrid")
	apply(t, s, strings.NewReplacer(`"One"`, `"Uno"`, `"Berlin"`, `"Madrid"`).Replace(doc))
	wantConfigs(t, s, sub, "Berlin* Berlin Paris* Paris Madrid")
	if !runs(s, "pinned.example.com") || runs(s, "moved.example.com") {
		t.Fatal("the rule isn't on the edit any more")
	}

	// What the provider has dropped is on this machine alone.
	p.set("/one-token", "Madrid")
	if _, err := s.UpdateSubscription(ctx, &pb.UpdateSubscriptionRequest{Id: sub}); err != nil {
		t.Fatal(err)
	}
	doc, notes = export(t, s)
	contains(t, strings.Join(notes, "\n"), `rule "pin" is pinned to`)
	if res := apply(t, s, doc); len(res.Changes) != 0 {
		t.Fatalf("applying what was exported changed\n%s", lines(res.Changes))
	}
}

// A setup cut short while it was saving is undone with the edits there were.
func TestUndoingASetupBringsEditsBack(t *testing.T) {
	ctx := context.Background()
	s, _, sub, ids := editedProvider(t)
	if _, err := s.AlterConfig(ctx, &pb.AlterConfigRequest{SubscriptionId: sub, ConfigId: ids["Berlin"], Json: named("Mine", "mine.example.com")}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(s.dir, "*", sub+".json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the subscription's file: %q, %v", files, err)
	}
	edited, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.subs.Alter(ctx, sub, new("Half applied"), nil, nil); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(s.dir, files[0])
	if err != nil {
		t.Fatal(err)
	}
	journal, _ := json.Marshal(map[string]any{"files": map[string]any{filepath.ToSlash(rel): edited}})
	if err := os.WriteFile(filepath.Join(s.dir, setupJournal), journal, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = s.xray.Close()
	xc := xray.New("")
	t.Cleanup(func() { _ = xc.Close() })
	again := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	boot(t.Context(), t, again, s.dir)
	c, err := again.subs.Config(sub, ids["Berlin"])
	if err != nil || c.Name != "Mine" || !c.Edited() {
		t.Fatalf("after the undo = %+v, %v", c, err)
	}
	wantConfigs(t, again, sub, "Mine* Berlin Paris")
	if got, err := again.subs.Get(sub); err != nil || got.Name != "One" {
		t.Fatalf("the subscription wasn't undone: %v, %v", got, err)
	}
}
