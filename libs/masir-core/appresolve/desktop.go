package appresolve

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

var desktopScanBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 4*1024)
		return &b
	},
}

// Desktop is the routing-relevant part of a desktop entry.
type Desktop struct {
	Name       string
	Exec       string
	Type       string
	NoDisplay  bool
	Hidden     bool
	OnlyShowIn []string
	NotShowIn  []string
	Flatpak    string // X-Flatpak app id, when Flatpak exported the entry
	path       string
}

// Scope is the application identity this entry runs under: the Flatpak app id
// it declares, or the snap its launcher points at. Empty when it names neither.
func (d Desktop) Scope() Scope {
	if id := strings.TrimSpace(d.Flatpak); id != "" {
		return Scope{Kind: "flatpak", ID: id}
	}
	for _, token := range Tokenize(d.Exec) {
		if isSnapBinPath(token) {
			return Scope{Kind: "snap", ID: filepath.Base(token)}
		}
	}
	return Scope{}
}

// Listed reports whether a menu would show this entry: an application that is
// not hidden from menus. Settings panels, actions and deprecated entries set
// NoDisplay or Hidden and are not apps a user routes.
func (d Desktop) Listed() bool {
	if d.NoDisplay || d.Hidden {
		return false
	}
	if d.Type != "" && d.Type != "Application" {
		return false
	}
	for desktop := range strings.SplitSeq(os.Getenv("XDG_CURRENT_DESKTOP"), ":") {
		if desktop == "" {
			continue
		}
		if slices.Contains(d.NotShowIn, desktop) {
			return false
		}
		if slices.Contains(d.OnlyShowIn, desktop) {
			return true
		}
	}
	return d.OnlyShowIn == nil
}

// FromDesktop reads the routing and visibility fields of [Desktop Entry].
func FromDesktop(path string) (Desktop, error) {
	f, err := os.Open(path)
	if err != nil {
		return Desktop{}, err
	}
	defer f.Close()
	d := Desktop{path: path}
	inEntry := false
	seenEntry := false
	bufPtr := desktopScanBufPool.Get().(*[]byte)
	defer func() {
		if cap(*bufPtr) <= 64*1024 {
			*bufPtr = (*bufPtr)[:0]
			desktopScanBufPool.Put(bufPtr)
		}
	}()
	sc := bufio.NewScanner(f)
	sc.Buffer(*bufPtr, 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			if line == "[Desktop Entry]" {
				inEntry = true
				seenEntry = true
			} else {
				if seenEntry {
					break
				}
				inEntry = false
			}
			continue
		}
		if !inEntry {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "Name":
			if d.Name == "" {
				d.Name = strings.TrimSpace(val)
			}
		case "Exec":
			if d.Exec == "" {
				d.Exec = strings.TrimSpace(val)
			}
		case "Type":
			if d.Type == "" {
				d.Type = strings.TrimSpace(val)
			}
		case "OnlyShowIn":
			d.OnlyShowIn = strings.Split(val, ";")
		case "NotShowIn":
			d.NotShowIn = strings.Split(val, ";")
		case "NoDisplay":
			if !d.NoDisplay {
				d.NoDisplay = strings.EqualFold(strings.TrimSpace(val), "true")
			}
		case "Hidden":
			if !d.Hidden {
				d.Hidden = strings.EqualFold(strings.TrimSpace(val), "true")
			}
		case "X-Flatpak":
			if d.Flatpak == "" {
				d.Flatpak = strings.TrimSpace(val)
			}
		}
	}
	return d, sc.Err()
}

// Value resolves the entry's Exec line to a routing value.
func (d Desktop) Value() (string, error) {
	return resolve(d.Exec, d.path)
}

// ResolveValue resolves the entry's Exec line to a routing value, falling back
// to observed when static resolution cannot name an executable.
func (d Desktop) ResolveValue(observed map[Scope][]string) string {
	if v, err := d.Value(); err == nil {
		return v
	}
	scope := d.Scope()
	if !scope.Valid() {
		return ""
	}
	return ObservedExecutable(observed[scope])
}
