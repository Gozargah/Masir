package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestIconSite(t *testing.T) {
	for raw, want := range map[string]string{
		"domain:github.com":     "github.com",
		"full:mail.google.com":  "google.com", // only the site, not the service
		"geosite:netflix":       "netflix.com",
		"www.bbc.co.uk":         "bbc.co.uk",
		"keyword:cdn":           "",
		"regexp:^a.*$":          "",
		"domain:nas.home":       "", // not public
		"domain:wiki.corp":      "",
		"full:192.168.1.1":      "",
		"geosite:category-news": "",
	} {
		if got := iconSite(raw); got != want {
			t.Errorf("iconSite(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSiteIconsLoadOnlyWhileConnected(t *testing.T) {
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	f := ukServers()
	f.rules = []*pb.RoutingRule{
		{RuleTag: "a", RuleJson: `{"domain":["domain:github.com"]}`, Target: "proxy"},
		{RuleTag: "b", RuleJson: `{"domain":["domain:noicon.org"]}`, Target: "proxy"},
		{RuleTag: "c", RuleJson: `{"domain":["domain:nas.home"]}`, Target: "direct"},
	}
	online := false
	f.siteIcon = func(site string) (*pb.GetSiteIconResponse, error) {
		switch {
		case !online:
			return nil, status.Error(codes.Unavailable, "no route")
		case site == "github.com":
			return &pb.GetSiteIconResponse{Image: picture.Bytes()}, nil
		}
		return nil, status.Error(codes.NotFound, "none")
	}
	a := newTestApp(f)
	a.d = &subscriptionLatencyDaemon{featureDaemon: &featureDaemon{fakeDaemon: f}} // its probes succeed
	a.siteIcons.dir = filepath.Join(t.TempDir(), "icons")
	asked := func(step func()) []string {
		f.calls = nil
		step()
		return slices.DeleteFunc(f.calls, func(c string) bool { return !strings.HasPrefix(c, "icon ") })
	}
	expect := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", what, got, want)
		}
	}
	power := func(a *app, on bool) { a.status.Settings.Power, a.status.XrayRunning = on, on }

	power(a, false)
	expect("off", asked(a.loadSiteIcons))
	power(a, true)
	expect("a dead connection isn't tried for every site", asked(a.loadSiteIcons), "icon github.com")
	online = true
	expect("a successful probe", asked(func() { a.refreshActiveLatency(context.Background()) }), "icon github.com", "icon noicon.org")
	expect("nothing left to ask", asked(a.loadSiteIcons))
	if a.siteIcons.known["github.com"] == nil {
		t.Fatal("the icon isn't shown")
	}

	// The saved copy serves the next run, connected or not, until it is old.
	next := newTestApp(f)
	next.siteIcons = siteIcons{dir: a.siteIcons.dir, known: map[string]*ui.Bitmap{}, settled: map[string]bool{}}
	power(next, false)
	expect("saved", asked(next.loadSiteIcons))
	if next.siteIcons.known["github.com"] == nil {
		t.Fatal("the saved icon wasn't used")
	}
	old := time.Now().Add(-2 * siteIconAge)
	if err := os.Chtimes(filepath.Join(a.siteIcons.dir, "github.com"), old, old); err != nil {
		t.Fatal(err)
	}
	next.siteIcons.settled = map[string]bool{"noicon.org": true}
	power(next, true)
	expect("an old icon", asked(next.loadSiteIcons), "icon github.com")
}
