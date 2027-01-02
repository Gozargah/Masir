package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Gozargah/Masir/libs/masir-core/appresolve"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

type ruleApp struct {
	Name, Path, Icon string
	nameLower        string
	searchLower      string
	Running          bool
}

func (v ruleApp) withSearch() ruleApp {
	if v.nameLower == "" {
		v.nameLower = strings.ToLower(v.Name)
	}
	if v.searchLower == "" {
		v.searchLower = strings.ToLower(v.Name + " " + v.Path)
	}
	return v
}

const (
	ruleAppsAll = iota
	ruleAppsManual
)

const (
	rulePickerListHeight float32 = 280
	// rulePickerListInset is the list's horizontal padding. Group headers
	// cancel it and add it back, so their strip reaches both edges while
	// their text stays over the rows.
	rulePickerListInset float32 = 6
)

const ruleAppLineBreakError = "Choose paths without line breaks. No paths were added."

type ruleAppItem struct {
	group         string
	app           ruleApp
	selectedGroup bool
}

type ruleAppState struct {
	dirty                            bool
	count                            int
	all, filtered, chosen            []ruleApp
	items                            []ruleAppItem
	listHeight                       float32
	query, lastQuery, err, lastMatch string
	tab, lastTab                     int
	loading, picking                 bool
	list                             listState
	selected                         map[string]bool
	custom                           map[string]ruleApp
	session                          *int
}

func (a *app) loadRuleApps() {
	token := new(int)
	a.ruleApps = ruleAppState{loading: true, lastTab: -1, session: token, custom: map[string]ruleApp{}}
	a.syncRuleAppSelection()
	a.async(func() {
		apps, err := discoverRuleApps()
		a.postUI(func() {
			if a.ruleApps.session != token {
				return
			}
			a.ruleApps.all = apps
			a.ruleApps.loading = false
			if err != nil && a.ruleApps.err == "" {
				a.ruleApps.err = reportError("List apps", err, "couldn't load apps. Add a path manually")
				if errors.Is(err, errNotAllApps) { // what did come is listed
					a.ruleApps.err = errNotAllApps.Error()
				}
			}
			a.filterRuleApps()
		})
	})
}

func (a *app) syncRuleAppSelection() {
	st := &a.ruleApps
	match := a.rulePage.values["process"]
	if st.selected != nil && st.lastMatch == match {
		return
	}
	entries := a.rulePage.entriesFor("process")
	st.selected = make(map[string]bool, len(entries))
	for _, path := range entries {
		st.selected[path] = true
	}
	st.lastMatch = match
	st.count = len(entries)
	st.dirty = true
}

func (a *app) filterRuleApps() {
	st := &a.ruleApps
	resetScroll := st.query != st.lastQuery || st.tab != st.lastTab
	st.filtered = nil
	q := strings.ToLower(strings.TrimSpace(st.query))
	known := map[string]bool{}
	add := func(v ruleApp) {
		if q == "" || strings.Contains(v.withSearch().searchLower, q) {
			st.filtered = append(st.filtered, v)
		}
	}
	st.chosen = nil
	for _, v := range st.all {
		known[v.Path] = true
		add(v)
		if st.selected[v.Path] {
			st.chosen = append(st.chosen, v)
		}
	}
	for path, on := range st.selected {
		if !on || known[path] {
			continue
		}
		v, ok := st.custom[path]
		if !ok {
			v = ruleApp{Name: fallbackName(path), Path: path, Icon: strings.TrimSuffix(path, "/")}.withSearch()
		}
		st.chosen = append(st.chosen, v)
	}
	sortApps := func(a, b ruleApp) int {
		al, bl := a.withSearch().nameLower, b.withSearch().nameLower
		if n := strings.Compare(al, bl); n != 0 {
			return n
		}
		return strings.Compare(a.Path, b.Path)
	}
	slices.SortFunc(st.filtered, sortApps)
	slices.SortFunc(st.chosen, sortApps)
	st.items = nil
	height := float32(8)
	if len(st.chosen) > 0 {
		st.items = append(st.items, ruleAppItem{group: "Selected"})
		height += 25
		for _, v := range st.chosen {
			st.items = append(st.items, ruleAppItem{app: v, selectedGroup: true})
			height += 48
		}
	}
	if len(st.filtered) > 0 {
		st.items = append(st.items, ruleAppItem{group: "Apps"})
		height += 25
		for _, v := range st.filtered {
			st.items = append(st.items, ruleAppItem{app: v})
			height += 48
		}
	}
	st.listHeight = height
	st.lastQuery, st.lastTab = st.query, st.tab
	st.dirty = false
	if resetScroll {
		st.list.ScrollTo(0, s.Start)
	}
	st.list.Key = func(i int) any {
		if i < 0 || i >= len(st.items) {
			return nil
		}
		v := st.items[i]
		return fmt.Sprintf("%s/%t/%s", v.group, v.selectedGroup, v.app.Path)
	}
	st.list.Header = func(i int) bool { return i >= 0 && i < len(st.items) && st.items[i].group != "" }
	st.list.Label = func(i int) string {
		if i < 0 || i >= len(st.items) {
			return ""
		}
		v := st.items[i]
		if v.group != "" {
			return v.group
		}
		return v.app.Name
	}
}

// A selected path must fit on one line of the manual process editor.
func (st *ruleAppState) checkSelectionPaths(paths ...string) bool {
	for _, path := range paths {
		if strings.ContainsAny(path, "\r\n") {
			st.err = ruleAppLineBreakError
			return false
		}
	}
	if len(paths) > 0 && st.err == ruleAppLineBreakError {
		st.err = ""
	}
	return true
}

func (a *app) addPickedRuleApps(paths []string, directory bool) {
	st := &a.ruleApps
	if a.rulePage.busy {
		return
	}
	if !st.checkSelectionPaths(paths...) {
		return
	}
	if st.custom == nil {
		st.custom = map[string]ruleApp{}
	}
	for _, path := range paths {
		if directory || strings.HasSuffix(path, ".app") {
			path = strings.TrimRight(path, "/\\") + "/"
		}
		st.selected[path] = true
		st.custom[path] = ruleApp{Name: fallbackName(path), Path: path, Icon: strings.TrimSuffix(path, "/")}.withSearch()
	}
	if len(paths) > 0 {
		st.tab = ruleAppsAll
		st.query = ""
		a.applyRuleApps()
	}
}
func (a *app) pickRuleApp(directory bool) {
	st := &a.ruleApps
	if st.picking || a.rulePage.busy {
		return
	}
	st.picking = true
	token := st.session
	options := mygo.OpenDialogOptions{Title: "Choose application", Directory: directory, Multiple: true}
	if directory {
		options.Title = "Choose folder"
	} else if runtime.GOOS == "darwin" {
		options.DefaultPath = "/Applications"
	}
	if a.pickerParent != nil {
		options.Parent = a.pickerParent()
	}
	open := a.openRuleDialog
	if open == nil {
		open = mygo.Dialog.Open
	}
	a.async(func() {
		paths, err := open(options)
		a.postUI(func() {
			if a.ruleApps.session != token {
				return
			}
			st.picking = false
			if err != nil {
				st.err = reportError("Choose app", err, "couldn't open the picker. Enter the path manually")
				return
			}
			a.addPickedRuleApps(paths, directory)
		})
	})
}

func (a *app) ruleAppsEditor(p palette) {
	st := &a.ruleApps
	a.syncRuleAppSelection()
	ui.Column().Style(s.NoShrink(true)).Children(func() {
		ui.Row().Style(s.Padding(6, 8), s.NoShrink(true)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
				scope := ruleSegments("app-scope", &st.tab, p, "Apps", "Manual")
				scope.Disabled(binding(a, func() bool { return a.rulePage.busy }))
				scope.OnChange(func() {
					defer a.refreshUI()
					a.rulePage.triggerReveal()
				})
			})
		})
		ui.DynamicOn(binding(a, func() int { return st.tab }), func(int) {
			panelBar(p, func() {
				if st.tab == ruleAppsManual {
					label("Executable names and paths", sizeCaption, 16, 500, p.muted).Style(s.Grow(1))
				} else {
					searchInput("app-search", &st.query, "Search applications…", p, a)
				}
			}, func() {
				ui.Row().Style(s.Gap(2)).Children(func() {
					pick := iconButton("pick-executable", iconApp, "Choose application", p, iconMD, variantSubtle, 12)
					pick.Disabled(binding(a, func() bool { return a.rulePage.busy }))
					pick.OnClick(func() {
						defer a.refreshUI()
						if !st.picking {
							a.pickRuleApp(false)
						}
					})
					pickDir := iconButton("pick-directory", iconFolder, "Choose folder", p, iconMD, variantSubtle, 12)
					pickDir.Disabled(binding(a, func() bool { return a.rulePage.busy }))
					pickDir.OnClick(func() {
						defer a.refreshUI()
						if !st.picking {
							a.pickRuleApp(true)
						}
					})
				})
			})
			if st.tab == ruleAppsManual {
				ui.Column().Style(s.Padding(8), s.Gap(6)).Children(func() {
					label("One executable name or full path per line. End a folder path with / to include its applications.", sizeMicro, 15, 400, p.muted)
					value := a.rulePage.values["process"]
					paths := labeledInput(p, "process-paths", "Application paths", &value, "Any application", iconTerminal, p.muted, 180, nil, a).AutoFocus()
					paths.Disabled(binding(a, func() bool { return a.rulePage.busy }))
					paths.OnChange(func() { a.rulePage.values["process"] = value; a.syncRuleAppSelection(); a.refreshUI() })
				})
			} else {
				ui.Dynamic(func() {
					a.uiRevision.Get()
					a.syncRuleAppSelection()
					if st.query != st.lastQuery || st.tab != st.lastTab || st.dirty {
						a.filterRuleApps()
					}
					if st.loading {
						ui.Row().Style(s.Padding(10), s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Spinner().Style(s.Width(12), s.Height(12))
							label("Finding installed applications…", sizeCaption, 16, 400, p.muted)
						})
					}
					if !st.loading && len(st.filtered) == 0 && st.err == "" {
						message := "No installed applications found. Choose an app or folder, or use Manual."
						switch {
						case st.query != "":
							message = "No matching applications."
						}
						label(message, sizeCaption, 16, 400, p.muted).Style(s.Padding(12, 10))
					}
					height := st.listHeight
					if height <= 0 {
						height = 8
					}
					containListScroll(indexedList(&st.list, len(st.items), func(i int) {
						if i < 0 || i >= len(st.items) {
							return
						}
						item := st.items[i]
						if item.group != "" {
							ui.Column().Style(s.Background(p.listHeader), s.Margin(0, -rulePickerListInset, 0, -rulePickerListInset)).Children(func() {
								ui.Row().Label("Application group "+item.group).Style(s.Height(22), s.Padding(0, 2*rulePickerListInset), s.Align(s.Center)).Children(func() {
									label(strings.ToUpper(item.group), sizeMicro, 14, 600, p.muted).Style(s.SingleLine(true))
								})
							})
							return
						}
						a.ruleAppRow(p, item.app)
					})).Label("Application choices").Style(s.Height(min(rulePickerListHeight, height)), s.NoShrink(true), s.Padding(0, rulePickerListInset, 4, rulePickerListInset), s.Gap(3)).ScrollbarInsets(s.Pad(0, 1, 0))
				})
			}
			ui.Dynamic(func() {
				a.uiRevision.Get()
				a.syncRuleAppSelection()
				if st.err != "" {
					label(st.err, sizeCaption, 16, 400, p.errorC).Style(s.Padding(6, 10))
				}
				ruleSelectionStatusRow(p, "Application selection status", "clear-apps", "Clear application selection", "Any application", st.count, a.rulePage.busy, true, func() {
					a.rulePage.values["process"] = ""
					a.syncRuleAppSelection()
				})
			})
		})

	})
}

func (a *app) ruleAppRow(p palette, v ruleApp) {
	st := &a.ruleApps
	selected := ui.NewSignal(st.selected[v.Path])
	row := ui.ToggleBase(selected).Key(v.Path).Label("Select "+v.Name).Disabled(binding(a, func() bool { return a.rulePage.busy })).Style(s.Padding(6), s.Gap(8), s.Radius(6), s.Align(s.Center), s.BorderWidth(1), s.BorderColor(s.Transparent), s.Cursor(s.CursorPointer))
	row.Style(s.Dynamic(func() s.Attr {
		if selected.Get() {
			return s.Of(s.Background(p.accentSurface), s.BorderWidth(1), s.BorderColor(p.borderFocus))
		}
		return s.Hover(s.Background(p.cardHover))
	}))
	row.Children(func() {
		ui.Dynamic(func() {
			a.uiIcons.Get()
			_, icon := a.apps.lookupRead(v.Icon, a.async, func() { a.post(func() { bump(a.uiIcons) }) })
			iconTile(p, func() {
				if icon != nil {
					ui.Image(icon).Style(s.Width(tw(7)), s.Height(tw(7))).Style(s.Radius(4), s.Margin(-4, 0, -4, 0)).Label("Picker application icon")
				} else {
					ui.Icon(iconApp).Style(s.FontSize(14), s.TextColor(p.muted))
				}
			})
			label(v.Name, sizeBody, 16, 500, p.text).Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.SingleLine(true))
			if v.Running {
				label("Running", sizeMicro, 14, 400, p.healthy).Label("Application is running").Style(s.NoShrink(true))
			}
			ui.Show(selected, func() { ui.Icon(iconCheck).Style(s.FontSize(12), s.TextColor(p.accent), s.NoShrink(true)) })
		})
	})
	row.OnChange(func() {
		defer a.refreshUI()
		if a.rulePage.busy {
			selected.Set(st.selected[v.Path])
			return
		}
		if selected.Peek() && !st.checkSelectionPaths(v.Path) {
			selected.Set(false)
			return
		}
		st.selected[v.Path] = selected.Peek()
		a.applyRuleApps()
	})
}

// Discovery runs outside the frame. Launcher identities are resolved to process
// paths; desktop files and shell:AppsFolder identifiers are never routing matches.
func discoverRuleApps() ([]ruleApp, error) {
	if !mygo.App.IsReady() {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ruleAppsLimit)
	defer cancel()
	return listRuleApps(ctx)
}

var (
	// ruleAppsLimit bounds the whole listing. Tests shorten it.
	ruleAppsLimit = limits.Local
	// Where the applications come from, so that tests can stand in for the system.
	installedApps = func() ([]mygo.InstalledApp, error) { return mygo.Shell.InstalledApps() }
	observedApps  = appresolve.ObservedApps
	runningApps   = runningRuleApps

	errNotAllApps = errors.New("Couldn't list all apps.")
)

// beforeEnd is what call returns, unless ctx ends first: some of these calls can't be told to
// stop, and are left behind.
func beforeEnd[T any](ctx context.Context, call func() T) (T, bool) {
	done := make(chan T, 1)
	go func() { done <- call() }()
	select {
	case v := <-done:
		return v, true
	case <-ctx.Done():
		var none T
		return none, false
	}
}

// listRuleApps gathers what it can until ctx ends.
func listRuleApps(ctx context.Context) ([]ruleApp, error) {
	type apps struct {
		list []mygo.InstalledApp
		err  error
	}
	var installed []mygo.InstalledApp
	var err error
	if runtime.GOOS != "windows" {
		list := installedApps
		got, _ := beforeEnd(ctx, func() apps { l, e := list(); return apps{l, e} })
		installed, err = got.list, got.err
	}
	var out []ruleApp
	if runtime.GOOS == "windows" {
		// Start-menu shortcuts carry the actual executable, unlike AppsFolder IDs.
		data, e := ruleCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `[Console]::OutputEncoding=[System.Text.Encoding]::UTF8
$w=New-Object -ComObject WScript.Shell
$desktop=@(@(($env:APPDATA+'\Microsoft\Windows\Start Menu\Programs'),($env:ProgramData+'\Microsoft\Windows\Start Menu\Programs')) | ForEach-Object {
 Get-ChildItem -LiteralPath $_ -Filter *.lnk -Recurse -ErrorAction SilentlyContinue
} | ForEach-Object {
 $s=$w.CreateShortcut($_.FullName)
 if($s.TargetPath -like '*.exe'){[pscustomobject]@{Name=$_.BaseName;Path=$s.TargetPath;Icon=$s.TargetPath}}
})
$packaged=@(Get-AppxPackage -ErrorAction SilentlyContinue | ForEach-Object {
 $p=$_
 $m=Get-AppxPackageManifest -Package $p -ErrorAction SilentlyContinue
 foreach($a in $m.Package.Applications.Application){
  if($a.Executable -and $a.Executable -notmatch '\$'){
   $path=Join-Path $p.InstallLocation $a.Executable
   if(Test-Path -LiteralPath $path -PathType Leaf){[pscustomobject]@{Name=$p.Name;Path=$path;Icon=$path}}
  }
 }
})
ConvertTo-Json -InputObject @($desktop+$packaged) -Compress`).Output()
		if e == nil {
			e = json.Unmarshal(data, &out)
		}
		if e != nil {
			err = fmt.Errorf("Couldn't list installed apps; choose an executable manually.")
		}
	} else {
		// Entries the static resolver cannot name are filled from the running
		// app itself: its cgroup says which executable it really is.
		var observed map[appresolve.Scope][]string
		if runtime.GOOS == "linux" {
			observed, _ = beforeEnd(ctx, observedApps)
		}
		for _, v := range installed {
			path := v.Path
			if runtime.GOOS == "linux" {
				path = desktopExecutable(path, observed)
				if path == "" {
					continue
				}
			}
			if runtime.GOOS == "darwin" {
				path = strings.TrimSuffix(path, "/") + "/"
			}
			out = append(out, ruleApp{Name: v.Name, Path: path, Icon: v.Path})
		}
	}
	type processes struct {
		list []ruleApp
		err  error
	}
	list := runningApps
	got, _ := beforeEnd(ctx, func() processes { l, e := list(ctx); return processes{l, e} })
	if got.err != nil && err == nil {
		err = fmt.Errorf("Couldn't list running apps; installed apps and manual picking are still available.")
	}
	if ctx.Err() != nil {
		err = errNotAllApps
	}
	return mergeInstalledRuleApps(out, got.list, runtime.GOOS), err
}

// Process enumeration only annotates installed launchers. A service or helper can
// never turn into an application choice just because it is running.
func mergeInstalledRuleApps(installed, running []ruleApp, platform string) []ruleApp {
	active := map[string]bool{}
	activeBase := map[string]bool{}
	for _, v := range running {
		active[ruleAppIdentity(v.Path, platform)] = true
		activeBase[ruleAppBasename(v.Path)] = true
	}
	seen := map[string]bool{}
	var out []ruleApp
	for _, v := range installed {
		key := ruleAppIdentity(v.Path, platform)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		v.Running = active[key]
		// Bare process rules match the basename of the running path.
		if !v.Running && key != "" && !strings.ContainsAny(key, `/\`) {
			v.Running = activeBase[key]
		}
		out = append(out, v.withSearch())
	}
	slices.SortFunc(out, func(a, b ruleApp) int { return strings.Compare(a.nameLower, b.nameLower) })
	return out
}

// ruleAppBasename is the process name xray derives for a running path.
func ruleAppBasename(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	path = strings.TrimRight(path, "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}
func ruleAppIdentity(path, platform string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if platform == "darwin" {
		if i := strings.Index(path, ".app/"); i >= 0 {
			path = path[:i+4]
		}
	}
	path = strings.TrimRight(path, "/")
	if platform == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func runningRuleApps(ctx context.Context) ([]ruleApp, error) {
	var paths []string
	switch runtime.GOOS {
	case "darwin":
		data, err := ruleCommand(ctx, "ps", "-axo", "comm=").Output()
		if err != nil {
			return nil, err
		}
		paths = strings.Split(string(data), "\n")
	case "linux":
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		for _, v := range entries {
			if path, err := os.Readlink(filepath.Join("/proc", v.Name(), "exe")); err == nil && !strings.HasSuffix(path, " (deleted)") {
				paths = append(paths, path)
			}
		}
	case "windows":
		data, err := ruleCommand(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; Get-Process | ForEach-Object { if ($_.Path) { $_.Path } }`).Output()
		if err != nil {
			return nil, err
		}
		paths = strings.Split(string(data), "\n")
	}
	var out []ruleApp
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if !filepath.IsAbs(path) {
			continue
		}
		if i := strings.Index(path, ".app/"); i >= 0 {
			path = path[:i+5]
		}
		out = append(out, ruleApp{Name: fallbackName(path), Path: path, Icon: strings.TrimSuffix(path, "/"), Running: true})
	}
	return out, nil
}

// desktopExecutable resolves a desktop entry to the value a process rule
// carries. Launcher entries (flatpak, snap, env) are decoded to the program
// they start — see appresolve; when static resolution cannot name one,
// observed fills it from the running app's cgroup.
func desktopExecutable(path string, observed map[appresolve.Scope][]string) string {
	d, err := appresolve.FromDesktop(path)
	if err != nil {
		return ""
	}
	return d.ResolveValue(observed)
}

func (a *app) applyRuleApps() {
	var paths []string
	for path, on := range a.ruleApps.selected {
		if on {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	a.rulePage.values["process"] = strings.Join(paths, "\n")
	a.ruleApps.lastMatch = a.rulePage.values["process"]
	a.ruleApps.count = len(paths)
	a.ruleApps.dirty = true
}
