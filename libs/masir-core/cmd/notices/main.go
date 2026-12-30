// Command notices writes the third-party notices every package ships: the Go modules in
// the CLI, the daemon and the app, and the data and driver bundled with them. Run it from
// the repository root after changing a dependency (`make notices`); -check only reports
// whether the committed file is current.
package main

import (
	"bytes"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const output = "apps/masir/THIRD_PARTY_NOTICES.txt"

//go:embed GPL-3.0.txt
var gpl3 string

const intro = `THIRD-PARTY NOTICES

Masir is licensed under the GNU Affero General Public License v3.0. Its source code is at
https://github.com/Gozargah/Masir

It is distributed with the work of others, listed here with their licenses.

XRAY-CORE

Masir contains Xray-core (https://github.com/XTLS/Xray-core), under the Mozilla Public
License 2.0. Masir changes some of its files. The changes are the patches/xray-*.patch
files in Masir's source code, for the version listed below, and are under the same license.

ROUTING DATA

geoip.dat and geosite.dat are unmodified files from
https://github.com/Loyalsoldier/v2ray-rules-dat, under the GNU General Public License v3.0.
The country addresses in geoip.dat come from https://github.com/Loyalsoldier/geoip, under
CC BY-SA 4.0 (https://creativecommons.org/licenses/by-sa/4.0/) and the GNU General Public
License v3.0.

This product includes GeoLite2 data created by MaxMind, available from
https://www.maxmind.com.

FLAGS

The country flags in the desktop app are from flag-icons
(https://github.com/lipis/flag-icons), under the MIT license.

WINTUN

Masir for Windows contains the unmodified wintun.dll from https://www.wintun.net, under the
Prebuilt Binaries License.

SHARE LINKS

Masir contains link.wasm, unmodified, from the @gozargah/xray-schema package
(https://github.com/Gozargah/xray-schema), under the GNU Lesser General Public License
v3.0. scripts/update-link-wasm.sh in Masir's source code names its version and replaces it.
`

type module struct{ path, version, dir string }

func main() {
	check := flag.Bool("check", false, "fail if the committed notices are out of date")
	flag.Parse()
	if err := run(*check); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(check bool) error {
	modules, err := shipped()
	if err != nil {
		return err
	}
	text, err := render(modules)
	if err != nil {
		return err
	}
	if !check {
		return os.WriteFile(output, text, 0o644)
	}
	current, err := os.ReadFile(output)
	if err != nil {
		return err
	}
	// A Windows checkout may have CRLF line endings.
	if !bytes.Equal(bytes.ReplaceAll(current, []byte("\r\n"), []byte("\n")), text) {
		return errors.New(output + " is out of date; run make notices")
	}
	return nil
}

// shipped lists the modules compiled into any package on any system.
func shipped() ([]module, error) {
	seen := map[string]module{}
	for _, app := range []string{"apps/masir", "apps/masir-gui"} {
		for _, goos := range []string{"darwin", "linux", "windows", "freebsd"} {
			// -e: listing another system's packages needs its cgo files to be left out.
			cmd := exec.Command("go", "list", "-e", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", ".")
			cmd.Dir = app
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64")
			cmd.Stderr = os.Stderr
			out, err := cmd.Output()
			if err != nil {
				return nil, fmt.Errorf("list %s for %s: %w", app, goos, err)
			}
			for line := range strings.Lines(string(out)) {
				f := strings.Split(strings.TrimSpace(line), "\t")
				if len(f) == 3 && f[1] != "" { // workspace modules have no version
					seen[f[0]] = module{f[0], f[1], f[2]}
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("no modules found")
	}
	out := make([]module, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b module) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)`)

func render(modules []module) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(intro)
	b.WriteString("\nGO MODULES\n\n")
	b.WriteString("Source code of each version: https://proxy.golang.org/<module>/@v/<version>.zip\n\n")
	// Many modules share one text; print it once, under all of them.
	users, order := map[string][]string{}, []string{}
	add := func(user, text string) {
		text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
		if users[text] == nil {
			order = append(order, text)
		}
		users[text] = append(users[text], user)
	}
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	goLicense, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE"))
	if err != nil {
		return nil, err
	}
	add("The Go standard library", string(goLicense))
	for _, m := range modules {
		fmt.Fprintf(&b, "  %s %s\n", m.path, m.version)
		entries, err := os.ReadDir(m.dir)
		if err != nil {
			return nil, err
		}
		found := false
		for _, e := range entries {
			if e.IsDir() || !licenseFile.MatchString(e.Name()) {
				continue
			}
			text, err := os.ReadFile(filepath.Join(m.dir, e.Name()))
			if err != nil {
				return nil, err
			}
			found = true
			add(m.path, string(text))
		}
		if !found {
			return nil, fmt.Errorf("%s has no license file", m.path)
		}
	}
	add("geoip.dat and geosite.dat", gpl3)
	for _, f := range [][2]string{
		{"Country flags", "apps/masir-gui/resources/flags.LICENSE.txt"},
		{"wintun.dll", "libs/masir-daemon/internal/wintun/LICENSE.txt"},
		{"link.wasm", "libs/masir-daemon/internal/sharelink/LICENSE.txt"},
	} {
		text, err := os.ReadFile(f[1])
		if err != nil {
			return nil, err
		}
		add(f[0], string(text))
	}
	for _, text := range order {
		fmt.Fprintf(&b, "\n%s\n%s\n\n%s\n", strings.Repeat("=", 80), strings.Join(users[text], "\n"), text)
	}
	return b.Bytes(), nil
}
