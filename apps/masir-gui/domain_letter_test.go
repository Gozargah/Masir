package main

import "testing"

func TestCleanRuleDomain(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"google.com", "google.com"},
		{"domain:google.com", "google.com"},
		{"full:google.com", "google.com"},
		{"geosite:google", "google.com"},
		{"geosite:github", "github.com"},
		{"geosite:youtube", "youtube.com"},
		{"geosite:netflix", "netflix.com"},
		{"geosite:google@cn", "google.com"},
		{"*.example.com", "example.com"},
		{".example.com", "example.com"},
		{"https://sub.domain.org/path", "sub.domain.org"},
		{"domain:sub.domain.org:8080", "sub.domain.org"},
		{"geosite:category-ads", ""},
		{"geosite:category-ads-all", ""},
		{"geosite:geolocation-!cn", ""},
		{"geosite:cn", ""},
		{"geosite:ir", ""},
		{"regexp:^.*\\.google\\.com$", ""},
		{"", ""},
		{"   ", ""},
	}

	for _, c := range cases {
		got := cleanRuleDomain(c.input)
		if got != c.want {
			t.Errorf("cleanRuleDomain(%q) = %q, want %q", c.input, got, c.want)
		}
	}
}

func TestDomainLetter(t *testing.T) {
	for raw, want := range map[string]string{
		"domain:github.com":     "G",
		"full:mail.example.com": "E",
		"keyword:cdn":           "C",
		"www.bbc.co.uk":         "B",
		"regexp:^a.*$":          "",
	} {
		if got := domainLetter(raw); got != want {
			t.Errorf("domainLetter(%q) = %q, want %q", raw, got, want)
		}
	}
}
