package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestEditingALocalServerInUseAppliesOrRollsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	on(t, s)
	sub, ids := addSub(t, s, "Main")
	dup, err := s.DuplicateConfig(ctx, &pb.DuplicateConfigRequest{SubscriptionId: sub, ConfigId: ids["Main"]})
	if err != nil {
		t.Fatal(err)
	}
	id := dup.Config.Id
	if _, err := s.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: dup.SubscriptionId, ConfigId: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: "pin", RuleJson: `{"domain":["full:pin.test"]}`, Target: "config:" + dup.SubscriptionId + "/" + id}); err != nil {
		t.Fatal(err)
	}

	edited := trojan("edited.example.com")
	res, err := s.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: id, Json: &edited, ExpectedContentId: dup.Config.ContentId})
	if err != nil {
		t.Fatal(err)
	}
	if res.Config.Id != id || res.Config.Address != "edited.example.com" || !strings.Contains(string(s.config), "edited.example.com") {
		t.Fatalf("edit didn't reach what runs: %+v", res.Config)
	}
	if got := route(t, s, "pin.test"); got != "sub-"+dup.SubscriptionId+"-"+id {
		t.Fatalf("pinned rule -> %s after an edit", got)
	}

	// The document was opened before that edit, so saving it now would undo the edit.
	if _, err := s.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: id, Json: &edited, ExpectedContentId: dup.Config.ContentId}); status.Code(err) != codes.Aborted {
		t.Fatalf("stale edit: %v", err)
	}

	// An edit that passes the checks but can't be applied: the server is put back.
	s.shuttingDown.Store(true)
	refused := trojan("refused.example.com")
	_, err = s.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: id, Json: &refused})
	s.shuttingDown.Store(false)
	if err == nil {
		t.Fatal("an edit that wasn't applied was reported as saved")
	}
	kept, err := s.subs.Config(subs.LocalID, id)
	if err != nil || kept.Address != "edited.example.com" {
		t.Fatalf("after a failed apply the server is %+v, %v", kept, err)
	}
	if a, _ := s.subs.Active(); !strings.Contains(string(a.Outbound), "edited.example.com") {
		t.Fatalf("selection kept the refused edit: %s", a.Outbound)
	}

	// Deleting it: the pin falls back, the selection keeps running from its copy.
	if _, err := s.RemoveLocalConfig(ctx, &pb.RemoveLocalConfigRequest{ConfigId: id}); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, s); !st.ActiveStale || st.FellBackRules != 1 {
		t.Fatalf("status after delete = %+v", st)
	}
}

func TestLocalServersRefuseLocalFilesForRoot(t *testing.T) {
	ctx := context.Background()
	s := newTestServer(t)
	cert := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(cert, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	good, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: trojan("a.example.com"), Name: "Mine"})
	if err != nil || len(good.Configs) != 1 || good.Configs[0].Name != "Mine" {
		t.Fatalf("import: %+v, %v", good, err)
	}
	s.id.Privileged = true
	bad := strings.Replace(trojan("b.example.com"), `"security":"tls"`, `"security":"tls","tlsSettings":{"masterKeyLog":"`+filepath.ToSlash(cert)+`"}`, 1)
	if _, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: bad}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("import of a config naming a file: %v", err)
	}
	if _, err := s.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: good.Configs[0].Id, Json: &bad}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("edit naming a file: %v", err)
	}
	res, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: "[" + bad + "," + trojan("c.example.com") + "]"})
	if err != nil || len(res.Configs) != 1 || res.Skipped != 1 {
		t.Fatalf("mixed import: %+v, %v", res, err)
	}
	listed, err := s.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{})
	if err != nil || !listed.SupportsLocalConfigs || len(listed.Subscriptions) != 1 || !listed.Subscriptions[0].Local || listed.Subscriptions[0].ConfigCount != 2 {
		t.Fatalf("list: %+v, %v", listed, err)
	}
	if s.subCount.Load() != 0 {
		t.Fatal("the user's own list was counted as a subscription")
	}
}

// A share link is kept as JSON, and any server gives its link back.
func TestShareLinksInAndOut(t *testing.T) {
	ctx := t.Context()
	s := newTestServer(t)
	const link = "trojan://secret@a.test:443?security=tls&sni=a.test#Mine"
	res, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: link})
	if err != nil || len(res.Configs) != 1 || res.Configs[0].Name != "Mine" {
		t.Fatalf("import = %+v, %v", res, err)
	}
	doc, err := s.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: res.SubscriptionId, ConfigId: res.Configs[0].Id})
	if err != nil || !strings.Contains(doc.Json, `"protocol":"trojan"`) || strings.Contains(doc.Json, "://") {
		t.Fatalf("saved %q, %v", doc.GetJson(), err)
	}
	got, err := s.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: res.SubscriptionId, ConfigId: res.Configs[0].Id})
	if err != nil || got.Link != link {
		t.Fatalf("link = %q, %v", got.GetLink(), err)
	}

	sub, ids := addSub(t, s, "Main")
	if got, err := s.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: sub, ConfigId: ids["Main"]}); err != nil || !strings.HasPrefix(got.Link, "trojan://") {
		t.Fatalf("provider's link = %q, %v", got.GetLink(), err)
	}
	if _, err := s.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: sub, ConfigId: "gone"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing server: %v", err)
	}
	if _, err := s.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: "https://a.test/sub"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("subscription link: %v", err)
	}
}
