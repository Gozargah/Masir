package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func subOrder(t *testing.T, s *Server) []string {
	t.Helper()
	res, err := s.ListSubscriptions(context.Background(), &pb.ListSubscriptionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.SupportsMovingSubscriptions {
		t.Fatal("the daemon doesn't say it can move subscriptions")
	}
	var ids []string
	for _, sub := range res.Subscriptions {
		ids = append(ids, sub.Id)
	}
	return ids
}

// touchesNothingThatRuns makes a move and checks that the running Xray, its config, the saved
// state and the selection stay exactly as they were, that domain still goes where it did, and
// that a start after the move would run the same config, byte for byte.
func touchesNothingThatRuns(t *testing.T, s *Server, domain string, move func()) {
	t.Helper()
	// compose builds what a start would run now, which a restart after the move would.
	compose := func() []byte {
		t.Helper()
		active, err := s.subs.Active()
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		p, _, err := s.composeLocked(s.state, active, nil, true, "", false)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	xrayFile := filepath.Join(s.dir, "xray.json")
	written, err := os.Stat(xrayFile)
	if err != nil {
		t.Fatal(err)
	}
	applied, config, composed, st := s.routingGeneration, s.config, compose(), statusOf(t, s)
	goes, rules := route(t, s, domain), len(s.state.Rules)
	stateFiles := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, name := range []string{"active.json", "settings.json", "routing.json", "inbounds.json", "outbounds.json"} {
			if raw, err := os.ReadFile(filepath.Join(s.dir, name)); err == nil {
				out[name] = string(raw)
			}
		}
		return out
	}
	saved := stateFiles()
	if len(saved) == 0 {
		t.Fatal("no saved state to compare")
	}
	changes, unsubscribe := s.changes.subscribe()
	defer unsubscribe()

	move()

	select {
	case <-changes:
	default:
		t.Fatal("a second client isn't told about the move")
	}
	if s.routingGeneration != applied || !bytes.Equal(s.config, config) {
		t.Fatal("a move applied a config")
	}
	if now, err := os.Stat(xrayFile); err != nil || !now.ModTime().Equal(written.ModTime()) {
		t.Fatalf("a move wrote xray.json: %v", err)
	}
	if !bytes.Equal(compose(), composed) {
		t.Fatal("the order feeds the config")
	}
	for name, was := range saved {
		if stateFiles()[name] != was {
			t.Fatalf("a move changed %s", name)
		}
	}
	if got := route(t, s, domain); got != goes || len(s.state.Rules) != rules {
		t.Fatalf("%s goes to %s, was %s", domain, got, goes)
	}
	now := statusOf(t, s)
	if now.Revision <= st.Revision {
		t.Fatal("the status revision didn't move on")
	}
	now.Revision = st.Revision
	now.UptimeSeconds = st.UptimeSeconds
	if !proto.Equal(now, st) {
		t.Fatalf("status = %v\nwas %v", now, st)
	}
}

// Nothing that runs follows the order of the subscriptions, so a move leaves the running
// Xray, its config, the selection and the pinned rules exactly as they were.
func TestMovingSubscriptionsNeverTouchesRouting(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	subA, idsA := addSub(t, s, "Main")
	subB, idsB := addSub(t, s, "Netflix")
	subC, _ := addSub(t, s, "Third")
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subA, ConfigId: idsA["Main"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{
		RuleTag: "netflix", RuleJson: `{"domain":["full:netflix.test"]}`, Target: "config:" + subB + "/" + idsB["Netflix"],
	}); err != nil {
		t.Fatal(err)
	}
	on(t, s)
	if got := route(t, s, "netflix.test"); got != "sub-"+subB+"-"+idsB["Netflix"] {
		t.Fatalf("pinned rule -> %s", got)
	}
	touchesNothingThatRuns(t, s, "netflix.test", func() {
		if _, err := s.MoveSubscriptions(ctx, &pb.MoveSubscriptionsRequest{Ids: []string{subC, subB}, BeforeId: subA}); err != nil {
			t.Fatal(err)
		}
	})
	if got := subOrder(t, s); !slices.Equal(got, []string{subC, subB, subA}) {
		t.Fatalf("order = %v", got)
	}
}

func TestRefusedSubscriptionMove(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	subA, _ := addSub(t, s, "A")
	subB, _ := addSub(t, s, "B")
	subC, _ := addSub(t, s, "C")
	if _, err := s.RemoveSubscription(ctx, &pb.RemoveSubscriptionRequest{Id: subB}); err != nil {
		t.Fatal(err)
	}
	revision := s.changes.revision.Load()
	for name, tc := range map[string]struct {
		req  *pb.MoveSubscriptionsRequest
		want codes.Code
	}{
		"before one removed meanwhile": {&pb.MoveSubscriptionsRequest{Ids: []string{subC}, BeforeId: subB}, codes.NotFound},
		"one removed meanwhile":        {&pb.MoveSubscriptionsRequest{Ids: []string{subC, subB}, BeforeId: subA}, codes.NotFound},
		"nothing":                      {&pb.MoveSubscriptionsRequest{BeforeId: subA}, codes.InvalidArgument},
		"twice":                        {&pb.MoveSubscriptionsRequest{Ids: []string{subC, subC}}, codes.InvalidArgument},
		"before itself":                {&pb.MoveSubscriptionsRequest{Ids: []string{subC}, BeforeId: subC}, codes.InvalidArgument},
	} {
		if _, err := s.MoveSubscriptions(ctx, tc.req); status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
	if got := subOrder(t, s); !slices.Equal(got, []string{subA, subC}) {
		t.Fatalf("order = %v", got)
	}
	// A move to where it already is succeeds, and there is nothing to tell anyone.
	if _, err := s.MoveSubscriptions(ctx, &pb.MoveSubscriptionsRequest{Ids: []string{subA}, BeforeId: subC}); err != nil {
		t.Fatal(err)
	}
	if s.changes.revision.Load() != revision {
		t.Fatal("clients were told about moves that changed nothing")
	}
}

// Subscriptions from before places were saved when one is added get theirs when the daemon
// starts, so one whose file can't be read later keeps its place through a move.
func TestBootSavesThePlacesOfSubscriptions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir, err := paths.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	st := store.State{Settings: store.DefaultSettings()}
	st.Settings.AlwaysOnProxy = false
	st.Settings.ProxyPort = freePort(t)
	if err := store.Save(dir, st); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "subscriptions")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	const older, newer = "00000000000000aa", "00000000000000bb"
	// Checked just now, so the start refreshes neither while the test ends.
	checked := time.Now().UTC().Format(time.RFC3339)
	for id, created := range map[string]string{newer: "2026-02-01T00:00:00Z", older: "2026-01-01T00:00:00Z"} {
		raw := fmt.Sprintf(`{"id":%q,"name":%q,"url":"https://%s.example.com/sub","createdAt":%q,"checkedAt":%q}`, id, id, id, created, checked)
		if err := os.WriteFile(filepath.Join(folder, id+".json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	xc := xray.New("")
	defer xc.Close()
	s := New(xc, identity.Identity{UID: os.Getuid(), GID: os.Getgid(), Name: "tester"})
	boot(ctx, t, s, dir)
	raw, err := os.ReadFile(filepath.Join(folder, "order.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved struct{ Subscriptions []string }
	if err := json.Unmarshal(raw, &saved); err != nil || !slices.Equal(saved.Subscriptions, []string{older, newer}) {
		t.Fatalf("saved order = %s, %v; want the older subscription first", raw, err)
	}
}
