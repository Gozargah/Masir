package rulename

import (
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The app's and the command line's tests read the same table, and make each rule their own way.
func TestNames(t *testing.T) {
	raw, err := os.ReadFile("testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var table []struct {
		Rule, Target, Server, Name string
		Match                      json.RawMessage
		Taken                      []string
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	for _, tc := range table {
		got := New(string(tc.Match), cmp.Or(tc.Server, tc.Target), func(n string) bool { return slices.Contains(tc.Taken, n) })
		if got != tc.Name {
			t.Errorf("%s is named %q, want %q", tc.Rule, got, tc.Name)
		}
	}
}

// What only Xray JSON can write.
func TestNamesOfRawRules(t *testing.T) {
	for match, want := range map[string]string{
		`{"port":443}`:                        "443-direct",
		`{"domain":"x.com,example.com"}`:      "x-com-direct",
		`{"process":["self/"]}`:               "direct",
		`{"process":["/opt/tools/"]}`:         "tools-direct",
		`{"domain":[""],"network":"tcp,udp"}`: "tcp-direct",
		`{"attrs":{":method":"GET"}}`:         "rule-direct",
		`not JSON`:                            "rule-direct",
	} {
		if got := New(match, "direct", func(string) bool { return false }); got != want {
			t.Errorf("%s is named %q, want %q", match, got, want)
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"🇮🇷 Iranian websites-direct": "iranian-websites-direct",
		"10.0.0.0/8-direct":          "10-0-0-0-8-direct",
		"مثال-proxy":                 "proxy",
		"مثال":                       "rule",
		"masir-x":                    "rule-masir-x",
		"masir-":                     "rule-masir",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	long := Slug(strings.Repeat("very-long.example.com ", 5))
	if len(long) > longest || strings.HasSuffix(long, "-") {
		t.Errorf("a long name was not cut cleanly: %q", long)
	}
}
