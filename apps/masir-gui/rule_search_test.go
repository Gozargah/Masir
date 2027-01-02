package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// searchedRules are rules whose JSON, names and destinations share words with what people
// search for.
func searchedRules() []*pb.RoutingRule {
	rule := func(tag, match, target string) *pb.RoutingRule {
		return &pb.RoutingRule{RuleTag: tag, RuleJson: match, Target: target}
	}
	return []*pb.RoutingRule{
		rule("25-proxy", `{"port":"25"}`, "proxy"),
		rule("game-ports", `{"port":"1025,27015-27050","network":"udp"}`, "direct"),
		rule("spotify-direct", `{"process":["/Applications/Spotify.app/"]}`, "direct"),
		rule("youtube-block-2", `{"domain":["geosite:youtube","domain:posthog.com"]}`, "block"),
		rule("iran-banks-direct", `{"domain":["geosite:category-bank-ir"]}`, "direct"),
		rule("iran-proxy", `{"ip":["geoip:ir","10.1.2.0/24"]}`, "proxy"),
		rule("netflix-com-deutschland", `{"domain":["full:netflix.com"]}`, "config:s1/c2"),
		rule("proxyman", `{"process":["proxyman"]}`, "direct"),
		rule("torrents", `{"protocol":["bittorrent"]}`, "block"),
		rule("work", `{"source":["192.168.1.20"],"attrs":{":method":"GET"}}`, "outbound:warp"),
	}
}

func TestSearchFindsWhatARuleShowsAndMeans(t *testing.T) {
	a := newTestApp(ukServers())
	a.rules.rules = searchedRules()
	a.indexRules()
	for word, want := range map[string]string{
		// Words of a rule's JSON, which nobody sees. One rule has "port" in its name.
		"port": "game-ports", "domain": "", "geosite": "", "geoip": "", "process": "", "applications": "", "method": "", "config": "",
		// What it matches, by any name the app has for it.
		"spot": "spotify-direct", "You": "youtube-block-2", "posthog": "youtube-block-2", " netflix.com ": "netflix-com-deutschland",
		"bank": "iran-banks-direct", "iran": "iran-banks-direct iran-proxy", "category-bank-ir": "iran-banks-direct",
		"geosite:youtube": "youtube-block-2", "geoip:ir": "iran-banks-direct iran-proxy", "10.1.": "iran-proxy", "192.168": "work",
		"torrent": "torrents", "udp": "game-ports",
		// A port is found from its start.
		"25": "25-proxy", "27015": "game-ports", "270": "game-ports", "7015": "",
		// Where it goes, only as a whole word.
		"proxy": "25-proxy iran-proxy proxyman", "prox": "proxyman", "direct": "game-ports spotify-direct iran-banks-direct proxyman",
		"block": "youtube-block-2 torrents", "bloc": "", "germany": "netflix-com-deutschland", "deutschland": "netflix-com-deutschland",
		"german": "", "warp": "work", "war": "",
		// Its name for the terminal.
		"game-ports": "game-ports", "iran-proxy": "iran-proxy", "youtube-block-2": "youtube-block-2", "work": "work",
	} {
		a.ruleQuery = word
		var found []string
		for _, it := range a.ruleListItems() {
			if it.rule != nil {
				found = append(found, it.rule.RuleTag)
			}
		}
		if got := strings.Join(found, " "); got != want {
			t.Errorf("%q finds %q, want %q", word, got, want)
		}
	}
}

// An app can have another name than its file, which is read after the rules are.
func TestSearchFindsAnAppByItsOwnName(t *testing.T) {
	a := newTestApp(ukServers())
	a.ruleQuery = "music"
	if len(a.ruleListItems()) != 0 {
		t.Fatal("found before the name is known")
	}
	a.apps.known["/Applications/Spotify.app/"] = &appMeta{name: "Spotify Music"}
	a.apps.renamed++
	if items := a.ruleListItems(); len(items) != 1 || items[0].rule.RuleTag != "r3" {
		t.Fatalf("%+v", items)
	}
}

// The words are made once per rule, not for each search or frame.
func TestSearchReadsARuleOnce(t *testing.T) {
	a := newTestApp(ukServers())
	a.rules.rules = manyRules(200)
	a.indexRules()
	before := a.metaFor(a.rules.rules[1])
	for i := range 5 {
		a.ruleQuery = fmt.Sprint("cat", i)
		a.ruleListItems()
	}
	if after := a.metaFor(a.rules.rules[1]); len(before.words.names) == 0 || !slices.Equal(before.words.ports, after.words.ports) || len(a.rulesMetas) != 200 {
		t.Fatalf("%+v", after)
	}
}

func TestHasWord(t *testing.T) {
	for _, tc := range []struct {
		text, word string
		want       bool
	}{
		{"united kingdom", "kingdom", true}, {"united kingdom", "king", false}, {"proxyman proxy", "proxy", true},
		{"آلمان ۲", "آلمان", true}, {"آلمانی", "آلمان", false}, {"", "x", false}, {"x", "", false},
	} {
		if hasWord(tc.text, tc.word) != tc.want {
			t.Errorf("%q in %q: want %v", tc.word, tc.text, tc.want)
		}
	}
}
