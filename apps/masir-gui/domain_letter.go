package main

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/net/publicsuffix"

	"github.com/egoist/mygo"
)

// domainLetter is the letter a website rule's tile shows until its icon is here.
func domainLetter(raw string) string {
	d := cleanRuleDomain(raw)
	if site, err := publicsuffix.EffectiveTLDPlusOne(d); err == nil {
		d = site // mail.example.com is an E, not an M
	}
	for _, r := range d {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return string(unicode.ToUpper(r))
		}
	}
	return ""
}

// removeOldFavicons deletes the icons earlier versions downloaded for website rules.
func removeOldFavicons() {
	if dir, err := mygo.App.Path(mygo.PathCache); err == nil && dir != "" {
		_ = os.RemoveAll(filepath.Join(dir, "favicons"))
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		_ = os.RemoveAll(filepath.Join(dir, "masir", "favicons"))
	}
}

// cleanRuleDomain extracts the domain name a rule entry stands for.
// It handles domain rules, full domains, and geosite categories.
func cleanRuleDomain(raw string) string {
	d := strings.TrimSpace(raw)
	if i := strings.IndexByte(d, '@'); i != -1 {
		d = d[:i]
	}
	for _, prefix := range []string{"geosite:", "full:", "domain:", "regexp:", "keyword:"} {
		d = strings.TrimPrefix(d, prefix)
	}
	d = strings.TrimPrefix(d, "*.")
	d = strings.TrimPrefix(d, ".")
	d = strings.TrimPrefix(d, "https://")
	d = strings.TrimPrefix(d, "http://")
	if i := strings.IndexByte(d, '/'); i != -1 {
		d = d[:i]
	}
	if i := strings.IndexByte(d, ':'); i != -1 {
		d = d[:i]
	}
	d = strings.TrimSpace(strings.ToLower(d))
	if d == "" || strings.HasPrefix(d, "category-") || strings.HasPrefix(d, "geolocation-") {
		return ""
	}
	if strings.ContainsAny(d, "^$[]*+?\\!#%&'\"") {
		return ""
	}
	if strings.Contains(d, ".") {
		return d
	}
	// For geosite website codes without a dot (e.g. "google", "github", "youtube", "netflix")
	if len(d) > 2 {
		return d + ".com"
	}
	return ""
}
