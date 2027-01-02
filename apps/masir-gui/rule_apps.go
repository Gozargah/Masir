package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"github.com/Gozargah/Masir/libs/masir-core/appresolve"
)

type ruleApp struct {
	Name, Path, Icon string
	nameLower        string
	fileLower        string // the name of its file, which can be another
	searchLower      string
	Running          bool
}

func (v ruleApp) withSearch() ruleApp {
	if v.nameLower == "" {
		v.nameLower = strings.ToLower(v.Name)
	}
	if v.fileLower == "" {
		v.fileLower = strings.ToLower(fallbackName(v.Path))
	}
	if v.searchLower == "" {
		v.searchLower = strings.ToLower(v.Name + " " + v.Path)
	}
	return v
}

const ruleAppLineBreakError = "Choose paths without line breaks. No paths were added."

// ruleAppState is the apps of this machine.
type ruleAppState struct {
	all              []ruleApp
	rev              int // counts the lists
	err              string
	loading, picking bool
	session          *int // the editor that asked
}

// matching are the apps whose name or path has q in it.
func (st *ruleAppState) matching(q string) []ruleApp {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return st.all
	}
	var out []ruleApp
	for _, v := range st.all {
		if strings.Contains(v.searchLower, q) {
			out = append(out, v)
		}
	}
	return out
}

// loadRuleApps lists the apps anew, as some may run now that didn't. The last list stays up
// until then.
func (a *app) loadRuleApps() {
	token := new(int)
	a.ruleApps = ruleAppState{all: a.ruleApps.all, rev: a.ruleApps.rev, loading: true, session: token}
	a.async(func() {
		apps, err := discoverRuleApps()
		a.postUI(func() {
			if a.ruleApps.session != token {
				return
			}
			st := &a.ruleApps
			st.loading = false
			if err != nil {
				st.err = reportError("List apps", err, "couldn't list all of your apps. You can still paste a path")
			}
			if err == nil || len(apps) > 0 {
				st.all = apps
			}
			st.rev++
		})
	})
}

// A rule's entries are kept one a line, so a path has to fit on one.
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

// addPickedRuleApps takes what was chosen in the system's dialog. A folder, and a Mac app,
// ends in a slash: a rule on it covers the programs inside.
func (a *app) addPickedRuleApps(paths []string, directory bool) {
	st := &a.ruleApps
	if a.rulePage.busy || len(paths) == 0 || !st.checkSelectionPaths(paths...) {
		return
	}
	for i, path := range paths {
		if directory || strings.HasSuffix(path, ".app") {
			paths[i] = strings.TrimRight(path, "/\\") + "/"
		}
	}
	a.rulePage.add("process", paths...)
	if a.path == ruleAppPath {
		a.backToRule()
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
				st.err = reportError("Choose app", err, "couldn't open the picker. Paste the path instead")
				return
			}
			a.addPickedRuleApps(paths, directory)
		})
	})
}

// Discovery runs outside the frame. Launcher identities are resolved to process
// paths; desktop files and shell:AppsFolder identifiers are never routing matches.
func discoverRuleApps() ([]ruleApp, error) {
	if !mygo.App.IsReady() {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var installed []mygo.InstalledApp
	var err error
	if runtime.GOOS != "windows" {
		installed, err = mygo.Shell.InstalledApps()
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
			observed = appresolve.ObservedApps()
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
	running, runErr := runningRuleApps(ctx)
	if runErr != nil && err == nil {
		err = fmt.Errorf("Couldn't list running apps; installed apps and manual picking are still available.")
	}
	return mergeInstalledRuleApps(out, running, runtime.GOOS), err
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
