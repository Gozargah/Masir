package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestReadSetupServer(t *testing.T) {
	ctx := context.Background()
	link := "trojan://pw@home.example:443?security=tls&sni=home.example#Home"
	s, err := ReadSetupServer(ctx, link, "", false)
	if err != nil || s.Name != "Home" || s.ContentID == "" {
		t.Fatalf("%+v, %v", s, err)
	}
	// Its own document is the same server, and so is one under another name.
	again, err := ReadSetupServer(ctx, s.JSON, " Den\n", false)
	if err != nil || again.Name != "Den" || again.ContentID != s.ContentID {
		t.Errorf("%+v, %v; want the content id %s", again, err, s.ContentID)
	}
	for name, tc := range map[string]struct {
		text       string
		privileged bool
		want       string
	}{
		"two links":       {link + "\n" + strings.ReplaceAll(link, "home", "lab"), false, "one server, not 2"},
		"nonsense":        {"hello", false, ""},
		"files, for root": {`{"protocol":"trojan","settings":{"servers":[{"address":"a.example","port":443,"password":"x"}]},"streamSettings":{"security":"tls","tlsSettings":{"certificates":[{"certificateFile":"/etc/hosts","keyFile":"/etc/hosts"}]}}}`, true, ""},
	} {
		if _, err := ReadSetupServer(ctx, tc.text, "", tc.privileged); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "invalid argument") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckSetup(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	freedom := raw(`{"protocol":"freedom"}`)
	got := CheckSetup(t.TempDir(),
		[]SetupItem{{"socks", raw(`{"listen":"127.0.0.1","port":1080,"protocol":"socks"}`)}, {"bad", raw(`{"protocol":"nope"}`)}},
		[]SetupItem{{"exit", freedom}, {"block", freedom}},
		[]SetupRule{
			{"good", raw(`{"domain":["a.example"]}`), "outbound:exit"},
			{"pinned", raw(`{"port":"443"}`), "config:a/b"},
			{"no-geo", raw(`{"ip":["geoip:ir"]}`), "direct"},
			{"port", raw(`{"port":"abc"}`), "direct"},
			{"target", raw(`{"port":"1"}`), "outbound:gone"},
			{"word", raw(`{"port":"1"}`), "somewhere"},
		})
	want := []string{"inbound bad", "outbound block", "rule no-geo", "rule port", "rule target", "rule word"}
	var names []string
	for _, p := range got {
		names = append(names, p.Kind+" "+p.Name)
		if p.Message == "" || strings.HasSuffix(p.Message, "invalid argument") {
			t.Errorf("%s %s: %q", p.Kind, p.Name, p.Message)
		}
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("problems with %v, want %v", names, want)
	}
}
