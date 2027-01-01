package setup

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The names and values are written in one place and read in another.
func TestEverySettingIsReadAsItIsWritten(t *testing.T) {
	want := store.Settings{Fallback: store.FallbackDirect, ProxyPort: 7000, RulesEnabled: false, AllowLAN: true, AlwaysOnProxy: true,
		SubIntervalMinutes: 55, DoHDNS: "https://dns.example/q", DNSServers: []string{"9.9.9.9", "1.0.0.1"},
		XrayLogLevel: "debug", Analytics: false, TunGateway: "10.9.9.1/24", UpdateChannel: store.UpdateChannelBeta}
	written := setupfile.SettingsOf(&pb.Settings{Fallback: pb.Fallback_FALLBACK_DIRECT, ProxyPort: 7000, AllowLan: true, AlwaysOnProxy: true,
		SubIntervalMinutes: 55, DohDns: "https://dns.example/q", DnsServers: want.DNSServers,
		XrayLogLevel: "debug", TunGateway: "10.9.9.1/24", UpdateChannel: pb.UpdateChannel_UPDATE_CHANNEL_BETA})
	f := &setupfile.File{Version: 1, Settings: map[string]json.RawMessage{}}
	for _, s := range written {
		f.Settings[s.Key], _ = json.Marshal(s.Value)
	}
	w, problems := Read(t.Context(), f, nil)
	if len(problems) > 0 || len(w.settings) != len(settings) {
		t.Fatalf("read %d of %d settings: %q", len(w.settings), len(settings), problems)
	}
	got := store.DefaultSettings()
	for _, s := range settings {
		if err := s.set(&got, w.settings[s.key]); err != nil {
			t.Errorf("%s: %v", s.key, err)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if store.DefaultSettings().DoHDNS != setupfile.PublicDNS {
		t.Error("the default DNS server isn't the one --redact leaves in")
	}
	// Whoever adds a setting must decide whether a file has it. Power and Tun are what
	// `masir connect` decides.
	if n := reflect.TypeFor[store.Settings]().NumField(); n != len(settings)+2 {
		t.Errorf("%d settings are saved, and a setup file has %d", n, len(settings))
	}
}

func TestAFileWithTheRetiredTunDNSStillApplies(t *testing.T) {
	f, err := setupfile.Parse([]byte(`{"version":1,"settings":{"tunDns":["8.8.4.4"],"mixedPort":7000}}`))
	if err != nil {
		t.Fatal(err)
	}
	w, problems := Read(t.Context(), f, nil)
	if len(problems) > 0 || len(w.settings) != 1 || w.settings["mixedPort"] != "7000" {
		t.Errorf("read %v, %q", w.settings, problems)
	}
}

func TestTheDocumentedFileIsValid(t *testing.T) {
	page, err := os.ReadFile(filepath.FromSlash("../../../../docs/setup-file.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(strings.ReplaceAll(string(page), "\r\n", "\n"), "```json\n")
	doc, _, _ := strings.Cut(rest, "```")
	f, err := setupfile.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if _, problems := Read(t.Context(), f, func(subs.Config) error { return nil }); len(problems) > 0 || len(f.Rules) != 3 {
		t.Errorf("%d rules, %q", len(f.Rules), problems)
	}
}

func TestFewRulesMove(t *testing.T) {
	if got := movesTo([]string{"a", "b", "c", "d"}, []string{"b", "c", "d", "a"}); !slices.Equal(got, []ruleMove{{"a", 3}}) {
		t.Errorf("one rule moved to the end: %v", got)
	}
	for want, moves := range map[string][]ruleMove{
		"xab": nil, "axb": nil, "abx": nil, "xyab": nil, "x": nil,
		"xba": {{"a", 2}}, "bxya": {{"a", 3}},
	} {
		order := []string{"a", "b"}
		if want == "x" {
			order = nil
		}
		if got := movesTo(order, strings.Split(want, "")); !slices.Equal(got, moves) {
			t.Errorf("ab → %s with new ones: %v, want %v", want, got, moves)
		}
	}
	for range 200 {
		order := strings.Split("abcdefgh", "")
		want := slices.Clone(order)
		rand.Shuffle(len(want), func(i, j int) { want[i], want[j] = want[j], want[i] })
		// Taking the moved ones out leaves both in one order, and each is where it says.
		moves := movesTo(order, want)
		moved := func(name string) bool {
			return slices.ContainsFunc(moves, func(m ruleMove) bool { return m.name == name })
		}
		if a, b := slices.DeleteFunc(slices.Clone(order), moved), slices.DeleteFunc(slices.Clone(want), moved); !slices.Equal(a, b) {
			t.Fatalf("%v → %v with %v", order, want, moves)
		}
		for _, m := range moves {
			if want[m.to] != m.name {
				t.Fatalf("%v isn't in %v", m, want)
			}
		}
	}
}
