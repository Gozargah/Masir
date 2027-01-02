package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/appresolve"
	"github.com/Gozargah/Masir/libs/masir-core/geolists"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// friendlyCatalog maps known catalog geo entries to display labels for O(1) lookup.
var friendlyCatalog = func() map[string]string {
	m := make(map[string]string, len(geolists.CountrySites)+len(geolists.ServiceSites)+len(geolists.CountryAddresses)+len(geolists.ServiceAddresses))
	for _, list := range [][]geolists.List{geolists.CountrySites, geolists.ServiceSites, geolists.CountryAddresses, geolists.ServiceAddresses} {
		for _, e := range list {
			m[e.Value] = e.Label
		}
	}
	return m
}()

// friendly names a matcher value for display: a catalog label, an app's name, or itself.
func friendly(v string) string {
	if label, ok := friendlyCatalog[v]; ok {
		return label
	}
	if strings.HasSuffix(v, ".app/") {
		return strings.TrimSuffix(filepath.Base(strings.TrimSuffix(v, "/")), ".app") + ui.Dim(" (app)")
	}
	if code, ok := strings.CutPrefix(v, "geosite:"); ok {
		return humanizeSite(code)
	}
	if code, ok := strings.CutPrefix(v, "geoip:"); ok {
		return humanizeIP(code)
	}
	return v
}

// geoSource searches every category in the installed geosite.dat or geoip.dat, fetched
// from the daemon the first time the user types.
func geoSource(kind pb.GeoKind) *ui.PickSource {
	prefix, file, unit, name := "geosite:", "geosite.dat", "domain", humanizeSite
	if kind == pb.GeoKind_GEO_KIND_IP {
		prefix, file, unit, name = "geoip:", "geoip.dat", "range", humanizeIP
	}
	return &ui.PickSource{Label: "More in " + file, Load: func() ([]ui.PickItem, error) {
		res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ListGeoCategoriesResponse, error) {
			return c.ListGeoCategories(ctx, &pb.ListGeoCategoriesRequest{Kind: kind})
		})
		if err != nil {
			return nil, errors.New(message(err))
		}
		items := make([]ui.PickItem, len(res.Categories))
		for i, cat := range res.Categories {
			n := int(cat.Entries)
			search := cat.Code
			if more := countrySearch(prefix + cat.Code); more != "" {
				search += " " + more
			}
			items[i] = ui.PickItem{
				Value:  prefix + cat.Code,
				Label:  name(cat.Code),
				Hint:   ui.Dim(fmt.Sprintf("%s%s · %d %s%s", prefix, cat.Code, n, unit, plural(n))),
				Search: search,
			}
		}
		return items, nil
	}}
}

func geoGroup(label string, entries []geolists.List) ui.PickGroup {
	g := ui.PickGroup{Label: label}
	for _, e := range entries {
		search := e.Value
		if more := countrySearch(e.Value); more != "" {
			search += " " + more
		}
		g.Items = append(g.Items, ui.PickItem{Value: e.Value, Label: e.Label, Hint: ui.Dim(e.Value), Search: search})
	}
	return g
}

var domainRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]{2,}$`)

func validateDomain(v string) error {
	for _, p := range []string{"geosite:", "domain:", "full:", "keyword:", "regexp:", "ext:"} {
		if strings.HasPrefix(v, p) && len(v) > len(p) {
			return nil
		}
	}
	if domainRe.MatchString(asciiLower(v)) {
		return nil
	}
	return fail("not a domain (or geosite:, domain:, full:, keyword:, regexp:)")
}

func asciiLower(s string) string {
	for i := range len(s) {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

func validateIP(v string) error {
	for _, p := range []string{"geoip:", "ext:"} {
		if strings.HasPrefix(v, p) && len(v) > len(p) {
			return nil
		}
	}
	if net.ParseIP(v) != nil {
		return nil
	}
	if _, _, err := net.ParseCIDR(v); err == nil {
		return nil
	}
	return fail("not an IP, CIDR or geoip:")
}

func validatePorts(v string) error {
	for _, part := range strings.Split(v, ",") {
		lo, hi, isRange := strings.Cut(strings.TrimSpace(part), "-")
		for _, p := range []string{lo, hi} {
			if p == "" && !isRange {
				continue
			}
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				return fail("ports are 1-65535, like 443 or 1000-2000, separated by commas")
			}
		}
	}
	return nil
}

func validateIPs(v string) error {
	for _, part := range strings.Split(v, ",") {
		if err := validateIP(strings.TrimSpace(part)); err != nil {
			return err
		}
	}
	return nil
}

// appGroups lists installed apps (macOS: a folder match on the bundle covers its helper
// processes too; Linux: every desktop entry, launchers resolved to their program) and
// running processes.
func appGroups() []ui.PickGroup {
	var groups []ui.PickGroup
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		var installed []ui.PickItem
		seen := map[string]bool{}
		for _, dir := range []string{"/Applications", "/System/Applications", filepath.Join(home, "Applications")} {
			matches, _ := filepath.Glob(filepath.Join(dir, "*.app"))
			for _, m := range matches {
				name := strings.TrimSuffix(filepath.Base(m), ".app")
				if seen[name] {
					continue
				}
				seen[name] = true
				installed = append(installed, ui.PickItem{Value: m + "/", Label: name, Hint: ui.Dim("app and its helpers"), Search: m})
			}
		}
		sort.Slice(installed, func(i, j int) bool { return strings.ToLower(installed[i].Label) < strings.ToLower(installed[j].Label) })
		groups = append(groups, ui.PickGroup{Label: "Installed", Items: installed})
	}
	if runtime.GOOS == "linux" {
		groups = append(groups, ui.PickGroup{Label: "Installed", Items: installedDesktopApps(desktopAppDirs())})
	}
	var running []ui.PickItem
	for _, name := range runningProcesses() {
		running = append(running, ui.PickItem{Value: name, Label: name, Hint: ui.Dim("process")})
	}
	groups = append(groups, ui.PickGroup{Label: "Running", Items: running})
	return groups
}

// installedDesktopApps lists the desktop entries on this machine, each resolved
// to the program (or sandbox path) a process rule can match. Entries whose
// launcher cannot be decoded are left out rather than guessed at — Manual still
// takes a name typed by hand.
func installedDesktopApps(dirs []string) []ui.PickItem {
	var installed []ui.PickItem
	seenIDs := map[string]bool{}
	seenValues := map[string]bool{}
	// Entries the static resolver cannot name are filled from the running app
	// itself: its cgroup says which executable it really is.
	var observed map[appresolve.Scope][]string
	if runtime.GOOS == "linux" {
		observed = appresolve.ObservedApps()
	}
	for _, dir := range dirs {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".desktop") {
				return nil
			}
			relative, err := filepath.Rel(dir, path)
			if err != nil {
				return nil
			}
			id := strings.ReplaceAll(filepath.ToSlash(relative), "/", "-")
			if seenIDs[id] {
				return nil
			}
			// Higher-priority entries mask the same ID even when hidden.
			seenIDs[id] = true
			d, err := appresolve.FromDesktop(path)
			if err != nil || !d.Listed() {
				return nil
			}
			value := d.ResolveValue(observed)
			if value == "" || seenValues[value] {
				return nil
			}
			seenValues[value] = true
			name := d.Name
			if name == "" {
				name = strings.TrimSuffix(entry.Name(), ".desktop")
			}
			installed = append(installed, ui.PickItem{Value: value, Label: name, Hint: ui.Dim("app"), Search: id})
			return nil
		})
	}
	sort.Slice(installed, func(i, j int) bool { return strings.ToLower(installed[i].Label) < strings.ToLower(installed[j].Label) })
	return installed
}

// desktopAppDirs is the search path of desktop entries: the XDG data dirs plus
// the directories flatpak and snapd export their launchers into.
func desktopAppDirs() []string {
	var dirs []string
	add := func(dir string) {
		// XDG paths must be absolute; a relative entry would make the picker
		// scan something like ./applications.
		if !filepath.IsAbs(dir) {
			return
		}
		for _, d := range dirs {
			if d == dir {
				return
			}
		}
		dirs = append(dirs, dir)
	}
	home, _ := os.UserHomeDir()
	dataHome := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(dataHome) {
		dataHome = filepath.Join(home, ".local", "share")
	}
	add(filepath.Join(dataHome, "applications"))
	dataDirs := os.Getenv("XDG_DATA_DIRS")
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	for _, dir := range strings.Split(dataDirs, ":") {
		add(filepath.Join(dir, "applications"))
	}
	add(filepath.Join(dataHome, "flatpak", "exports", "share", "applications"))
	add("/var/lib/flatpak/exports/share/applications")
	add("/var/lib/snapd/desktop/applications")
	return dirs
}

func runningProcesses() []string {
	args := []string{"-eo", "comm="}
	if runtime.GOOS == "darwin" {
		args = []string{"-axco", "comm="}
	}
	out, err := exec.Command("ps", args...).Output()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		n := strings.TrimSpace(l)
		if n == "" || seen[n] || strings.HasPrefix(n, "(") {
			continue
		}
		seen[n] = true
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	return names
}
