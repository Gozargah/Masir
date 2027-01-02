package main

import (
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/Gozargah/Masir/libs/masir-core/rulename"
)

var countryNameCache sync.Map // string(2 lowercase ASCII) -> string

// countryName returns the English name of a two-letter country code.
func countryName(code string) string {
	code = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(code), "!"))
	if code == "uk" {
		code = "gb"
	}
	if len(code) != 2 {
		return ""
	}
	if cached, ok := countryNameCache.Load(code); ok {
		return cached.(string)
	}
	region, err := language.ParseRegion(code)
	name := ""
	if err == nil {
		name = display.English.Regions().Name(region)
	}
	countryNameCache.Store(code, name)
	return name
}

// humanizeGeosite extracts human-readable title, flag, and icon for geosite codes. The words
// are the ones rules are named with.
func humanizeGeosite(code string) (title string, flag string, icon *ui.SVG, ok bool) {
	return geoPicture(rulename.Site, strings.TrimPrefix(code, "geosite:"), iconGlobe)
}

// humanizeGeoIP extracts human-readable title, flag, and icon for geoip codes.
func humanizeGeoIP(code string) (title string, flag string, icon *ui.SVG, ok bool) {
	return geoPicture(rulename.IP, strings.TrimPrefix(code, "geoip:"), iconLayers)
}

func geoPicture(titled func(string) (string, string, bool), code string, shape *ui.SVG) (title string, flag string, icon *ui.SVG, ok bool) {
	title, country, ok := titled(code)
	if !ok {
		return "", "", nil, false
	}
	if country != "" {
		flag = flagFor(country)
	}
	return title, flag, shape, true
}
