package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Gozargah/Masir/libs/masir-core/appresolve"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestInstalledRuleAppsNeverIncludeRunningServices(t *testing.T) {
	installed := []ruleApp{{Name: "Safari", Path: "/Applications/Safari.app/"}, {Name: "Terminal", Path: "/System/Applications/Utilities/Terminal.app/"}}
	running := []ruleApp{{Name: "appleaccountd", Path: "/usr/libexec/appleaccountd"}, {Name: "Safari Web Content", Path: "/Applications/Safari.app/Contents/Frameworks/WebKit.app/Contents/MacOS/WebKit"}}
	got := mergeInstalledRuleApps(installed, running, "darwin")
	if len(got) != 2 || got[0].Name != "Safari" || !got[0].Running || got[1].Running {
		t.Fatalf("wrong installed catalog: %+v", got)
	}
	windows := mergeInstalledRuleApps([]ruleApp{{Name: "Browser", Path: `C:\Program Files\Browser\Browser.exe`}, {Name: "Duplicate", Path: `c:\program files\browser\browser.exe`}}, []ruleApp{{Path: `c:\PROGRAM FILES\Browser\Browser.exe`}, {Path: `C:\Windows\System32\svchost.exe`}}, "windows")
	if len(windows) != 1 || !windows[0].Running {
		t.Fatalf("windows identity: %+v", windows)
	}
}
func appPickerTestFixture(a *app) {
	a.ruleApps = ruleAppState{selected: map[string]bool{}, lastTab: -1, all: []ruleApp{
		{Name: "Browser", Path: "/Applications/Browser.app/", Icon: "/Applications/Browser.app", Running: true},
		{Name: "Notes", Path: "/Applications/Notes.app/", Icon: "/Applications/Notes.app"},
	}}
	a.refreshUI()
	a.rulePage.expanded = "process"
	a.refreshUI()
	a.filterRuleApps()
}
func TestRuleAppSelectionAcrossTabsSearchAndManual(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Application paths"); ok {
		t.Fatal("manual input shown by default")
	}
	if err := tt.Click("Select Browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.rulePage.values["process"] != "/Applications/Browser.app/" || len(a.ruleApps.filtered) != 2 {
		t.Fatal("selection changed the installed catalog")
	}
	if err := tt.Click("Apps"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.chosen) != 1 || a.ruleApps.chosen[0].Name != "Browser" {
		t.Fatal("selected filter failed")
	}
	if err := tt.Click("Select Browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.chosen) != 0 || a.rulePage.values["process"] != "" {
		t.Fatal("deselection failed")
	}
	if err := tt.Click("Manual"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Application paths"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/Applications/Notes.app/\nmy-worker")
	tt.Frame()
	if err := tt.Click("Apps"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.chosen) != 2 {
		t.Fatalf("manual choices not retained: %+v", a.ruleApps.filtered)
	}
	if err := tt.Click("Apps"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.filtered) != 2 {
		t.Fatal("custom process leaked into installed choices")
	}
	if err := tt.Click("Search applications…"); err != nil {
		t.Fatal(err)
	}
	tt.Type("notes")
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.filtered) != 1 || a.ruleApps.filtered[0].Name != "Notes" {
		t.Fatal("search failed")
	}
	if err := tt.Click("Clear search"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if len(a.ruleApps.filtered) != 2 {
		t.Fatal("clearing search failed")
	}
	if _, ok := tt.Find("Application group Selected"); !ok {
		t.Fatal("missing selected group")
	}
	if _, ok := tt.Find("Running applications"); ok {
		t.Fatal("running filter still present")
	}

	if !strings.Contains(a.rulePage.values["process"], "my-worker") {
		t.Fatal("filtering dropped a manual matcher")
	}
}
func TestPickedRulePathsStayOutOfInstalledCatalog(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	a.addPickedRuleApps([]string{"/Tools/My Worker"}, true)
	a.filterRuleApps()
	if a.ruleApps.tab != ruleAppsAll || a.rulePage.values["process"] != "/Tools/My Worker/" || len(a.ruleApps.chosen) != 1 {
		t.Fatal("picked folder not selected")
	}
	a.ruleApps.tab = ruleAppsAll
	a.refreshUI()
	a.filterRuleApps()
	if len(a.ruleApps.filtered) != 2 {
		t.Fatal("picked folder became an installed application")
	}
}

func TestRulePickerRejectsPathsWithLineBreaks(t *testing.T) {
	for _, tc := range []struct {
		name, invalid string
		directory     bool
	}{
		{"folder with LF", "\n", true},
		{"application with CR", "\r", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.newRule()
			appPickerTestFixture(a)
			const existing = "/Applications/Browser.app/"
			a.ruleApps.selected[existing] = true
			a.refreshUI()
			a.applyRuleApps()
			before, err := a.rulePage.matchJSON()
			if err != nil {
				t.Fatal(err)
			}
			const valid = "/Tools/Notes"
			a.openRuleDialog = func(mygo.OpenDialogOptions) ([]string, error) {
				return []string{valid, tc.invalid}, nil
			}
			a.refreshUI()
			a.pickRuleApp(tc.directory)
			if a.ruleApps.err == "" || len(a.ruleApps.selected) != 1 || !a.ruleApps.selected[existing] || len(a.ruleApps.custom) != 0 {
				t.Fatal("invalid selection did not leave the existing selection intact with an error")
			}
			if after, err := a.rulePage.matchJSON(); err != nil || after != before {
				t.Fatalf("invalid selection changed the rule JSON: %s (%v)", after, err)
			}
			a.openRuleDialog = func(mygo.OpenDialogOptions) ([]string, error) {
				return []string{valid}, nil
			}
			a.refreshUI()
			a.pickRuleApp(tc.directory)
			want := valid
			if tc.directory {
				want += "/"
			}
			if a.ruleApps.err != "" || !a.ruleApps.selected[want] {
				t.Fatal("valid retry did not clear the error and add the selected path")
			}
		})
	}
}

func TestInstalledRuleAppSelectionRejectsLineBreaks(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	a.ruleApps.all[0].Path += "\n"
	a.refreshUI()
	a.filterRuleApps()
	tt := tester(a)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("Select Browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.ruleApps.err == "" || len(a.ruleApps.selected) != 0 || a.rulePage.values["process"] != "" {
		t.Fatal("installed path with a line break entered the rule")
	}
}

func TestRuleAccordionContentIsFullWidth(t *testing.T) {
	for _, key := range []string{"process", "domain", "destination"} {
		t.Run(key, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.newRule()
			appPickerTestFixture(a)
			a.rulePage.expanded = key
			a.refreshUI()
			tt := tester(a)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Resize(float32(panelWidth), float32(620))
			tt.Frame()
			tt.Frame()
			cardName, panelName := "Rule conditions", "Websites and domains options"
			if key == "process" {
				panelName = "Applications options"
			}
			if key == "destination" {
				cardName, panelName = "Rule destination", "Destination options"
			}
			card, ok := tt.Find(cardName)
			if !ok {
				t.Fatal("missing card")
			}
			panel, ok := tt.Find(panelName)
			if !ok {
				t.Fatal("missing panel")
			}
			if abs32(panel.X-card.X-1) > 0.5 || abs32(panel.W-card.W+2) > 0.5 {
				t.Fatalf("inset content: card=%+v panel=%+v", card, panel)
			}
		})
	}
}

func TestRuleAppRowSelectionChangesBorderAndBackground(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(map[bool]string{false: "light", true: "dark"}[dark], func(t *testing.T) {
			a := newTestApp(ukServers())
			a.newRule()
			appPickerTestFixture(a)
			tt := tester(a)
			tt.SetDark(dark)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			tt.Resize(float32(panelWidth), float32(620))
			tt.Frame()
			tt.Frame()
			row, ok := tt.Find("Select Browser")
			if !ok {
				t.Fatal("missing row")
			}
			sample := func(x, y float32) [3]uint32 {
				r, g, b, _ := tt.Image().At(int(x), int(y)).RGBA()
				return [3]uint32{r, g, b}
			}
			beforeBorder := sample(row.X, row.Y+row.H/2)
			beforeFill := sample(row.X+row.W-22, row.Y+row.H-4)
			if err := tt.Click("Select Browser"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			tt.Frame()
			afterBorder := sample(row.X, row.Y+row.H/2)
			afterFill := sample(row.X+row.W-22, row.Y+row.H-4)
			if beforeBorder == afterBorder || beforeFill == afterFill {
				t.Fatalf("selection is not visually distinct: border %v -> %v, fill %v -> %v", beforeBorder, afterBorder, beforeFill, afterFill)
			}
		})
	}
}
func TestRuleAppLongNamesStayInsideRows(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	a.ruleApps.all[0].Name = strings.Repeat("Very Long Application ", 12)
	a.refreshUI()
	a.filterRuleApps()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	running, ok := tt.Find("Application is running")
	if !ok {
		t.Fatal("missing running state")
	}
	list, ok := tt.Find("Application choices")
	if !ok {
		t.Fatal("missing choices")
	}
	if running.X+running.W > list.X+list.W || running.X < list.X || running.Y < list.Y || running.Y+running.H > list.Y+list.H {
		t.Fatalf("running state escaped list: status=%+v list=%+v", running, list)
	}
}
func TestRuleAppMatchesSurviveSaveAndReopen(t *testing.T) {
	f := &ruleEditorDaemon{fakeDaemon: ukServers()}
	a := newTestApp(f.fakeDaemon)
	a.d = f
	a.refreshUI()
	a.newRule()
	appPickerTestFixture(a)
	a.ruleApps.selected["/Applications/Browser.app/"] = true
	a.refreshUI()
	a.applyRuleApps()
	a.addPickedRuleApps([]string{"/Tools/Worker"}, true)
	a.rulePage.name = "Work apps"
	a.refreshUI()
	a.saveRule()
	if f.add == nil {
		t.Fatalf("not saved: %s", a.rulePage.err)
	}
	r := a.ruleByTag("Work apps")
	a.editRule(r)
	a.loadRuleApps()
	entries := ruleEntries("process", a.rulePage.values["process"])
	if len(entries) != 2 || !a.ruleApps.selected["/Tools/Worker/"] || !a.ruleApps.selected["/Applications/Browser.app/"] {
		t.Fatalf("lost matches: %v", entries)
	}
}
func TestStaleRuleAppDiscoveryCannotReplaceAnotherDraft(t *testing.T) {
	a := newTestApp(ukServers())
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	a.refreshUI()
	a.newRule()
	old := work[0]
	a.newRule()
	token := a.ruleApps.session
	a.rulePage.values["process"] = "my-worker"
	a.refreshUI()
	old()
	if a.ruleApps.session != token || !a.ruleApps.loading || a.rulePage.values["process"] != "my-worker" {
		t.Fatal("stale discovery changed the new draft")
	}
}

func TestRuleEditorPrefetchesAppsBeforeAccordionOpens(t *testing.T) {
	for _, edit := range []bool{false, true} {
		t.Run(fmt.Sprint("edit=", edit), func(t *testing.T) {
			a := newTestApp(ukServers())
			var work []func()
			a.async = func(fn func()) { work = append(work, fn) }
			a.refreshUI()
			if edit {
				a.editRule(a.ruleByTag("r3"))
			} else {
				a.newRule()
			}
			if !a.ruleApps.loading || len(work) != 3 || a.rulePage.expanded != "" {
				t.Fatal("opening the editor did not prefetch apps with the accordion closed")
			}
			if edit && !a.ruleApps.selected["/Applications/Spotify.app/"] {
				t.Fatal("prefetch lost the existing app selection")
			}
			work[0]()
			if a.ruleApps.loading {
				t.Fatal("prefetch did not finish before opening the accordion")
			}
			token := a.ruleApps.session
			a.toggleRuleAccordion("process")
			if len(work) != 3 {
				t.Fatal("opening Applications queued another discovery")
			}
			tt := tester(a)
			tt.Frame()
			if a.ruleApps.loading || a.ruleApps.session != token {
				t.Fatal("opening Applications restarted discovery")
			}
		})
	}
}

func TestRuleAppDialogHasOwnerAndCancelPreservesDraft(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	a.ruleApps.selected["/Applications/Browser.app/"] = true
	a.refreshUI()
	a.applyRuleApps()
	owner := &mygo.Window{}
	a.pickerParent = func() *mygo.Window { return owner }
	a.refreshUI()
	calls := 0
	a.openRuleDialog = func(opts mygo.OpenDialogOptions) ([]string, error) {
		calls++
		if opts.Parent != owner || !opts.Multiple || !opts.Directory {
			t.Fatal("picker was not attached to its owning window")
		}
		return nil, nil
	}
	a.refreshUI()
	a.pickRuleApp(true)
	if calls != 1 || a.ruleApps.picking || a.path != ruleEditPath || a.rulePage.values["process"] != "/Applications/Browser.app/" {
		t.Fatal("cancelled picker lost its draft")
	}
}

func TestRuleSegmentsShareTheFullContainerWidth(t *testing.T) {
	for _, options := range [][]string{{"Apps", "Manual"}, {"Category", "Domain"}, {"Any", "TCP", "UDP"}, {"Proxy", "Direct", "Block"}} {
		t.Run(options[0], func(t *testing.T) {
			selected := 0
			tt := newTestUI(func() {
				ui.Column().Style(s.Width(260)).Children(func() { ruleSegments("segments", &selected, paletteFor(), options...) })
			}, 300, 80)
			tt.Frame()
			tt.Frame()
			track, ok := tt.Find("segments")
			if !ok {
				t.Fatal("missing track")
			}
			var width float32
			for i, title := range options {
				r, ok := tt.Find(title)
				if !ok {
					t.Fatal(title)
				}
				if i == 0 {
					width = r.W
				} else if abs32(width-r.W) > 0.5 {
					t.Fatalf("unequal segment widths: %v vs %v", width, r.W)
				}
				if i == len(options)-1 && track.X+track.W-r.X-r.W > 10 {
					t.Fatal("unfilled track after last trigger")
				}
			}
		})
	}
}
func TestApplicationRowsHidePathsOutsideManual(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	if tt.HasText("/Applications/Browser.app/") {
		t.Fatal("installed path displayed in the app list")
	}
	if err := tt.Click("Select Browser"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.rulePage.values["process"] != "/Applications/Browser.app/" {
		t.Fatal("hiding the path changed its matcher")
	}
	if err := tt.Click("Manual"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Application paths"); !ok {
		t.Fatal("manual paths unavailable")
	}
}

func TestApplicationTabsFillTheirAccordion(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	panel, _ := tt.Find("Applications options")
	track, ok := tt.Find("Application source")
	if !ok {
		t.Fatal("missing tabs")
	}
	if abs32(track.W-panel.W+16) > 0.5 {
		t.Fatalf("tabs did not fill their padded container: track=%+v panel=%+v", track, panel)
	}
	var width float32
	for i, name := range []string{"Apps", "Manual"} {
		r, _ := tt.Find(name)
		if i == 0 {
			width = r.W
		} else if abs32(width-r.W) > 0.5 {
			t.Fatalf("unequal tab width for %s: %v vs %v", name, r.W, width)
		}
	}
}

func TestDesktopExecutableResolvesLaunchers(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	flatpak := write("spotify.desktop", "[Desktop Entry]\nName=Spotify\nExec=/usr/bin/flatpak run --command=spotify com.spotify.Client\n")
	if got := desktopExecutable(flatpak, nil); got != "" {
		t.Errorf("unverified Flatpak entry resolved to %q", got)
	}
	shell := write("shell.desktop", "[Desktop Entry]\nName=Shell\nExec=sh -c 'spotify --uri=%U'\n")
	if got := desktopExecutable(shell, nil); got != "" {
		t.Errorf("shell entry resolved to %q; want it left out of the list", got)
	}
	if runtime.GOOS != "windows" {
		if probe, err := exec.LookPath("ls"); err == nil {
			plain := write("ls.desktop", "[Desktop Entry]\nName=Ls\nExec="+probe+" %U\n")
			// Resolution follows symlinks; compare with the resolved probe (a
			// BusyBox host reports /bin/busybox for /bin/ls).
			want := probe
			if real, err := filepath.EvalSymlinks(probe); err == nil {
				want = real
			}
			if got := desktopExecutable(plain, nil); got != want {
				t.Errorf("plain entry resolved to %q; want %q", got, want)
			}
		}
	}
}

func TestMergeInstalledRuleAppsMatchesFlatpakBasenames(t *testing.T) {
	installed := []ruleApp{{Name: "Spotify", Path: "spotify"}}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/app/bin/spotify", true},
		{"/var/lib/flatpak/app/com.spotify.Client/x86_64/stable/revision/files/bin/spotify", true},
		{"/app/bin/spotify-helper", false},
	} {
		got := mergeInstalledRuleApps(installed, []ruleApp{{Path: tc.path}}, "linux")
		if len(got) != 1 || got[0].Running != tc.want {
			t.Errorf("running %q: got %+v, want Running=%v", tc.path, got, tc.want)
		}
	}
}

// Entries the static resolver cannot name are filled from the running app: its
// cgroup says which executable it really is, whatever wrapper it goes through.
func TestObservedValueFillsUnresolvableEntry(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "bitwarden_bitwarden.desktop")
	if err := os.WriteFile(p, []byte("[Desktop Entry]\nName=Bitwarden\nExec=/snap/bin/bitwarden %U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	observed := map[appresolve.Scope][]string{{Kind: "snap", ID: "bitwarden"}: {"bitwarden", "python3"}}
	if got := desktopExecutable(p, observed); got != "bitwarden" {
		t.Errorf("observed value = %q, want bitwarden (the interpreter is skipped)", got)
	}
	if got := desktopExecutable(p, nil); got != "" {
		t.Errorf("without an observation = %q, want empty", got)
	}
}

func TestRuleAppsListUsesTallerPickerHeight(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	a.ruleApps = ruleAppState{selected: map[string]bool{}, lastTab: -1}
	a.refreshUI()
	for i := range 30 {
		a.ruleApps.all = append(a.ruleApps.all, ruleApp{Name: fmt.Sprintf("App %d", i), Path: fmt.Sprintf("/Applications/App%d.app/", i)})
		a.refreshUI()
	}
	a.rulePage.expanded = "process"
	a.refreshUI()
	a.filterRuleApps()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	list, ok := tt.Find("Application choices")
	if !ok {
		t.Fatal("missing application choices")
	}
	if abs32(list.H-rulePickerListHeight) > 0.5 {
		t.Fatalf("Application choices height = %v, want %v", list.H, rulePickerListHeight)
	}
}

// The application picker's group headers are pinned full width like the
// rules and servers lists: they must start at the list's top edge, with no
// strip of the row under them showing above the header.
func TestRuleAppGroupHeadersPinToTheListTop(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	for i := 0; i < 12; i++ {
		a.ruleApps.all = append(a.ruleApps.all, ruleApp{
			Name: fmt.Sprintf("Example %02d", i),
			Path: fmt.Sprintf("/Applications/Example%02d.app/", i),
		})
	}
	a.refreshUI()
	a.filterRuleApps()
	tt := tester(a)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	tt.Frame()
	tt.Frame()
	list, ok := tt.Find("Application choices")
	if !ok {
		t.Fatal("missing application choices")
	}
	tt.Scroll(ui.Point{X: list.X + list.W/2, Y: list.Y + list.H/2}, 0, 120)
	tt.Frame()
	header, ok := tt.Find("Application group Apps")
	if !ok {
		t.Fatal("missing Applications group header")
	}
	if abs32(header.Y-list.Y) > 0.5 {
		t.Fatalf("group header starts at %.1f, list top is %.1f; the row above shows through", header.Y, list.Y)
	}
	if header.X > list.X+1 || header.X+header.W < list.X+list.W-1 {
		t.Fatalf("group header is %.1f..%.1f, list is %.1f..%.1f", header.X, header.X+header.W, list.X, list.X+list.W)
	}
}

// Production queues an icon wake and applies it between frames. A row built
// that way keeps its name and running badge at their real size, rather than
// rebuilding its children inside the build at zero width.
func TestRuleAppRowKeepsItsContentAfterIconWake(t *testing.T) {
	a := newTestApp(ukServers())
	a.newRule()
	appPickerTestFixture(a)
	var work []func()
	a.async = func(fn func()) { work = append(work, fn) }
	drain := func() {
		for len(work) > 0 {
			fn := work[0]
			work = work[1:]
			fn()
		}
	}
	tt := newTestUI(a.view, panelWidth, 620)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Resize(float32(panelWidth), float32(620))
	for i := 0; i < 3; i++ {
		tt.Frame()
		drain()
	}
	name, ok := tt.Find("Browser")
	if !ok {
		t.Fatalf("missing application row: %v", tt.Texts())
	}
	running, ok := tt.Find("Application is running")
	if !ok {
		t.Fatalf("missing running badge: %v", tt.Texts())
	}
	if name.W <= 0 || running.W <= 0 || running.H > 20 {
		t.Fatalf("icon wake collapsed the row: name=%+v running=%+v", name, running)
	}
}
